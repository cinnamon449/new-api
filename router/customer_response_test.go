package router

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// What InterAPI's providers sent in production on 2026-12-02 (values made up):
// a6api's cookie, credit and empty function_call; SI's cost header and Groq
// fields; InferHub's backend header, pool-mapped model, usage.cost and padding.
// citations and search_results are a search model's sources and must survive.
const (
	pooledModel        = "pool/" + relayTestModel
	providerChatReply  = `{"id":"chatcmpl-1","object":"chat.completion","created":1730000000,"model":"` + pooledModel + `","provider":"seller-1","x_groq":{"id":"req_1"},"p":"abc","citations":["https://example.com/a"],"search_results":[{"title":"A","url":"https://example.com/a"}],"choices":[{"index":0,"message":{"role":"assistant","content":"hi","refusal":"","tool_calls":[],"function_call":{"name":"","arguments":""},"extra_fields":null},"finish_reason":"stop","response_error":{"seller":"seller-1"}}],"usage":{"prompt_tokens":1000,"completion_tokens":2000,"total_tokens":3000,"prompt_tokens_details":{"cached_tokens":10},"cost":0.00001,"buyer_cost_micro":12,"credit":0.02,"quota":null}}`
	customerChatReply  = `{"id":"chatcmpl-1","object":"chat.completion","created":1730000000,"model":"` + relayTestModel + `","citations":["https://example.com/a"],"search_results":[{"title":"A","url":"https://example.com/a"}],"choices":[{"index":0,"message":{"role":"assistant","content":"hi","refusal":""},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":2000,"total_tokens":3000,"prompt_tokens_details":{"cached_tokens":10}}}`
	providerChatStream = "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"" + pooledModel + "\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\",\"reasoning_content\":\"think\",\"extra_fields\":null,\"function_call\":null,\"refusal\":\"\",\"tool_calls\":[]},\"finish_reason\":\"\"}],\"usage\":null,\"p\":\"abcdef\"}\n\n" +
		"data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"" + pooledModel + "\",\"choices\":[{\"index\":0,\"delta\":{\"content\":[{\"type\":\"thinking\",\"thinking\":[{\"type\":\"text\",\"text\":\" more\"}]},{\"type\":\"text\",\"text\":\"hi\"}],\"index\":0},\"finish_reason\":null}],\"p\":\"ab\"}\n\n" +
		"data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"" + pooledModel + "\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"\",\"function_call\":{\"arguments\":\"\",\"name\":\"\"},\"tool_calls\":[]},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"choices\":[],\"object\":\"chat.completion.chunk\",\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":2000,\"total_tokens\":3000,\"cost\":0.00001,\"buyer_cost_micro\":12}}\n\n" +
		"data: [DONE]\n\n"
)

var providerOnlyHeaders = map[string]string{
	"Set-Cookie":            "__ct=secret; Domain=api.reseller.example; Path=/",
	"X-Si-Buyer-Cost-Micro": "12",
	"X-Inferhub-Backend":    "node-1",
	"X-Ratelimit-Limit":     "1000",
	"X-Request-Id":          "upstream-1",
	"X-Powered-By":          "Express",
	"X-New-Api-Version":     "v0.0.0",
}

func respondLikeAProvider(w http.ResponseWriter, _ int, request capturedRequest) {
	for name, value := range providerOnlyHeaders {
		w.Header().Set(name, value)
	}
	if strings.Contains(request.Body, `"stream":true`) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, providerChatStream)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, providerChatReply)
}

func streamEvents(body string) []string {
	var events []string
	for line := range strings.SplitSeq(body, "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			events = append(events, data)
		}
	}
	return events
}

func TestCustomersDoNotSeeWhichProviderAnswered(t *testing.T) {
	harness := newRelayHarness(t)
	channel := harness.newChannel(constant.ChannelTypeOpenAI, "upstream-key")
	mapping := `{"` + relayTestModel + `":"` + pooledModel + `"}`
	channel.ModelMapping = &mapping
	harness.install(t, channel)
	harness.upstream.respond = respondLikeAProvider

	t.Run("chat completion", func(t *testing.T) {
		outcome := harness.post(t, "/v1/chat/completions", relayTestBody)

		require.Equal(t, http.StatusOK, outcome.status, outcome.body)
		assert.JSONEq(t, customerChatReply, outcome.body)
		assert.Equal(t, "application/json", outcome.header.Get("Content-Type"))
		for name := range providerOnlyHeaders {
			assert.Empty(t, outcome.header.Values(name), name)
		}
		assert.Equal(t, 1000, outcome.log.PromptTokens, "billing reads the provider's usage")
		assert.Equal(t, 2000, outcome.log.CompletionTokens)
	})

	t.Run("streamed chat completion", func(t *testing.T) {
		outcome := harness.post(t, "/v1/chat/completions", strings.Replace(relayTestBody, `"max_tokens":32`, `"max_tokens":32,"stream":true`, 1))

		require.Equal(t, http.StatusOK, outcome.status, outcome.body)
		want := []string{
			`{"id":"c","object":"chat.completion.chunk","created":1,"model":"` + relayTestModel + `","choices":[{"index":0,"delta":{"role":"assistant","content":"","reasoning_content":"think","refusal":""},"finish_reason":null}],"usage":null}`,
			`{"id":"c","object":"chat.completion.chunk","created":1,"model":"` + relayTestModel + `","choices":[{"index":0,"delta":{"content":"hi","reasoning_content":" more"},"finish_reason":null}]}`,
			`{"id":"c","object":"chat.completion.chunk","created":1,"model":"` + relayTestModel + `","choices":[{"index":0,"delta":{"content":""},"finish_reason":"stop"}]}`,
			`{"choices":[],"object":"chat.completion.chunk","usage":{"prompt_tokens":1000,"completion_tokens":2000,"total_tokens":3000}}`,
			`[DONE]`,
		}
		events := streamEvents(outcome.body)
		require.Len(t, events, len(want), outcome.body)
		for i, event := range events[:len(want)-1] {
			assert.JSONEq(t, want[i], event)
		}
		assert.Equal(t, 1000, outcome.log.PromptTokens, "billing reads the provider's usage")
	})

	t.Run("Claude messages", func(t *testing.T) {
		body := `{"model":"` + relayTestModel + `","max_tokens":32,"messages":[{"role":"user","content":"hello there"}]%s}`

		outcome := harness.post(t, "/v1/messages", strings.Replace(body, "%s", "", 1))
		require.Equal(t, http.StatusOK, outcome.status, outcome.body)
		assert.Equal(t, relayTestModel, gjson.Get(outcome.body, "model").String())

		outcome = harness.post(t, "/v1/messages", strings.Replace(body, "%s", `,"stream":true`, 1))
		require.Equal(t, http.StatusOK, outcome.status, outcome.body)
		assert.Contains(t, outcome.body, `"model":"`+relayTestModel+`"`)
		assert.NotContains(t, outcome.body, pooledModel)
		assert.NotContains(t, outcome.body, "buyer_cost_micro")
	})

	assert.Equal(t, pooledModel, gjson.Get(harness.upstream.captured()[0].Body, "model").String(), "the provider still gets the mapped model")
}

func TestCustomerChatCompletion(t *testing.T) {
	chat := &relaycommon.RelayInfo{OriginModelName: relayTestModel, RelayFormat: types.RelayFormatOpenAI, RelayMode: relayconstant.RelayModeChatCompletions}
	embeddings := &relaycommon.RelayInfo{OriginModelName: relayTestModel, RelayFormat: types.RelayFormatOpenAI, RelayMode: relayconstant.RelayModeEmbeddings}
	tests := []struct {
		name string
		info *relaycommon.RelayInfo
		data string
		want string
	}{
		{
			name: "an error in the middle of a stream keeps OpenAI's fields with hosts masked",
			info: chat,
			data: `{"error":{"message":"seller at https://api.reseller.example/v1 failed","type":"server_error","code":"502","metadata":{"provider_name":"Seller"}}}`,
			want: `{"error":{"message":"seller at https://***.example/*** failed","type":"server_error","code":"502"}}`,
		},
		{
			name: "a plain-text error is masked",
			info: chat,
			data: `{"error":"api.reseller.vip is down"}`,
			want: `{"error":"***.***.vip is down"}`,
		},
		{
			name: "a text completion",
			info: &relaycommon.RelayInfo{OriginModelName: relayTestModel, RelayFormat: types.RelayFormatOpenAI, RelayMode: relayconstant.RelayModeCompletions},
			data: `{"id":"cmpl-1","object":"text_completion","model":"` + pooledModel + `","choices":[{"index":0,"text":"hi","finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2,"cost":1}}`,
			want: `{"id":"cmpl-1","object":"text_completion","model":"` + relayTestModel + `","choices":[{"index":0,"text":"hi","finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`,
		},
		{
			name: "other endpoints are left alone",
			info: embeddings,
			data: `{"object":"list","data":[{"embedding":[1]}],"model":"` + pooledModel + `"}`,
			want: `{"object":"list","data":[{"embedding":[1]}],"model":"` + pooledModel + `"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.JSONEq(t, tt.want, service.CustomerChatCompletion(tt.info, tt.data))
		})
	}
	assert.Equal(t, ": keep-alive", service.CustomerChatCompletion(chat, ": keep-alive"), "text that is not a JSON object passes through")
}
