package router

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"unicode"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// a6api's wrapper around Alibaba's content filter, as a customer received it.
const resellerModerationError = `{"error":{"message":"请求参数不正确，请检查请求体后重试。 原因：请求中存在目标接口不支持的字段、缺少必填字段，或 JSON 格式不完整。 解决方案：请按目标接口文档检查参数名、字段类型和 JSON 格式；移除不支持的参数后重试。 request_id: 20261202104133347967558268d9d68clJPDef 上游说明：<400> ***.***.DataInspectionFailed: Input text data may contain inappropriate content.","type":"invalid_request","param":"","code":"invalid_request"}}`

const moderationMessage = "The model provider's content filter refused this request. It checks the whole conversation, so rephrasing the flagged part or switching models usually helps."

func containsHan(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}

func TestUpstreamErrorsReachTheCustomerInOurWords(t *testing.T) {
	previousErrorLog := constant.ErrorLogEnabled
	constant.ErrorLogEnabled = true
	t.Cleanup(func() { constant.ErrorLogEnabled = previousErrorLog })
	harness := newRelayHarness(t)
	harness.install(t, harness.newChannel(constant.ChannelTypeOpenAI, "upstream-key"))

	tests := []struct {
		name        string
		path        string
		body        string
		upstream    string
		messagePath string
		wantPrefix  string
		wantRawLog  string
	}{
		{
			name:        "reseller content filter on chat completions",
			path:        "/v1/chat/completions",
			body:        relayTestBody,
			upstream:    resellerModerationError,
			messagePath: "error.message",
			wantPrefix:  moderationMessage + " (request id:",
			wantRawLog:  "DataInspectionFailed",
		},
		{
			name:        "reseller content filter on messages",
			path:        "/v1/messages",
			body:        `{"model":"` + relayTestModel + `","max_tokens":32,"messages":[{"role":"user","content":"hello there"}]}`,
			upstream:    resellerModerationError,
			messagePath: "error.message",
			wantPrefix:  moderationMessage + " (request id:",
			wantRawLog:  "DataInspectionFailed",
		},
		{
			name:        "English upstream error keeps its text, type and code",
			path:        "/v1/chat/completions",
			body:        relayTestBody,
			upstream:    `{"error":{"message":"Invalid value for temperature","type":"invalid_request_error","code":"invalid_value"}}`,
			messagePath: "error.message",
			wantPrefix:  "Invalid value for temperature (request id:",
			wantRawLog:  "Invalid value for temperature",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			harness.upstream.respond = respondWith(http.StatusBadRequest, "application/json", tt.upstream)

			outcome := harness.post(t, tt.path, tt.body)

			require.Equal(t, http.StatusBadRequest, outcome.status, outcome.body)
			message := gjson.Get(outcome.body, tt.messagePath).String()
			assert.True(t, strings.HasPrefix(message, tt.wantPrefix), message)
			assert.False(t, containsHan(outcome.body), outcome.body)
			if tt.path == "/v1/chat/completions" && !containsHan(tt.upstream) {
				assert.Equal(t, "invalid_request_error", gjson.Get(outcome.body, "error.type").String())
				assert.Equal(t, "invalid_value", gjson.Get(outcome.body, "error.code").String())
			}
			var errorLog model.Log
			require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeError).Order("id DESC").First(&errorLog).Error)
			assert.Contains(t, errorLog.Content, tt.wantRawLog)
		})
	}
}

func TestUpstreamUserMessage(t *testing.T) {
	upstream := func(message string) *types.NewAPIError {
		return types.WithOpenAIError(types.OpenAIError{Message: message, Type: "invalid_request", Code: "invalid_request"}, http.StatusBadRequest)
	}
	tests := []struct {
		name string
		err  *types.NewAPIError
		want string
		ok   bool
	}{
		{
			name: "reseller parameter wrapper keeps the English reason",
			err:  upstream("请求参数不正确，请检查请求体后重试。 原因：请求中存在目标接口不支持的字段。 上游说明：<400> InvalidParameter: temperature must be <= 1.0"),
			want: "The model's provider rejected one of this request's parameters. Remove unusual parameters and try again. The provider said: temperature must be <= 1.0.",
			ok:   true,
		},
		{
			name: "parameter range in Chinese",
			err:  upstream("max_tokens参数非法：限制数值范围[1,16384]"),
			want: "The model's provider rejected one of this request's parameters. Remove unusual parameters and try again. The provider said: max_tokens must be within [1,16384].",
			ok:   true,
		},
		{
			name: "our balance at the provider is not the customer's",
			err:  upstream("Insufficient balance, please top up your account"),
			want: "This model's provider is unavailable because of an issue on our side, not with your account or balance. Try again later or switch models.",
			ok:   true,
		},
		{
			name: "no channel message hides our group",
			err:  upstream("No available channel for model glm-5.3 under group vip (distributor)"),
			want: "This model's provider cannot serve it right now. Nothing was charged. Try again later or switch models.",
			ok:   true,
		},
		{
			name: "reseller busy wrapper",
			err:  upstream("该商家上游正在限流，请稍后重试"),
			want: "This model's provider is busy or rate limited right now. Nothing was charged. Try again in a moment.",
			ok:   true,
		},
		{
			name: "provider SQL stays out of the reply",
			err:  upstream("Database error: (psycopg2.errors.UndefinedColumn) column users.discord_id does not exist"),
			want: "The model's provider could not complete this request. Please try again, or switch models.",
			ok:   true,
		},
		{
			name: "unknown Chinese text without an English reason",
			err:  upstream("某个未知的错误，请联系客服"),
			want: "The model's provider could not complete this request. Please try again, or switch models.",
			ok:   true,
		},
		{
			name: "unknown Chinese text keeps its English reason",
			err:  upstream("模型调用失败：Upstream connection reset by peer while reading"),
			want: "The model's provider could not complete this request. Please try again, or switch models. The provider said: Upstream connection reset by peer while reading.",
			ok:   true,
		},
		{
			name: "ordinary English text is left alone",
			err:  upstream("Invalid value for temperature"),
		},
		{
			name: "the gateway's own errors are left alone",
			err:  types.NewError(errors.New("令牌额度已用尽"), types.ErrorCodeInsufficientUserQuota),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := service.UpstreamUserMessage(tt.err)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

// With the auto group and cross-group retry, a retry that finds no channel left
// used to answer 500 "No available channel for model ... under group auto
// (retry)" and hide what the provider said.
func TestRetriesThatRunOutOfChannelsKeepTheProvidersError(t *testing.T) {
	previousRetryTimes := common.RetryTimes
	common.RetryTimes = 1
	t.Cleanup(func() { common.RetryTimes = previousRetryTimes })
	previousUsableGroups := setting.UserUsableGroups2JSONString()
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default group","auto":"Auto"}`))
	t.Cleanup(func() { require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(previousUsableGroups)) })
	harness := newRelayHarness(t)
	require.NoError(t, model.DB.Model(&model.Token{}).Where("id = ?", harness.tokenID).Updates(map[string]any{"group": "auto", "cross_group_retry": true}).Error)
	harness.install(t, harness.newChannel(constant.ChannelTypeOpenAI, "upstream-key"))
	harness.upstream.respond = respondWith(http.StatusBadGateway, "application/json", `{"error":{"message":"Invalid tool schema: 'nope' is not valid","type":"invalid_request_error","code":"3260"}}`)

	outcome := harness.post(t, "/v1/chat/completions", relayTestBody)

	require.Equal(t, http.StatusBadGateway, outcome.status, outcome.body)
	assert.True(t, strings.HasPrefix(gjson.Get(outcome.body, "error.message").String(), "Invalid tool schema: 'nope' is not valid (request id:"), outcome.body)
	assert.Equal(t, "3260", gjson.Get(outcome.body, "error.code").String())
}
