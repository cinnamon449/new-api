package service

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/MoeForge/moego/regexp"
	"github.com/QuantumNous/new-api/relaykit/types"
)

// The rules, markers and detail extraction below are adapted from UnoRouter's
// fork of new-api (github.com/unorouter/new-api, service/upstream_class.go,
// AGPL-3.0). InterAPI keeps only the customer wording: routing, failover and
// channel health stay as upstream new-api decides them.

type upstreamMessageRule struct {
	// markers are lowercase; the upstream text is lowercased before matching.
	markers []string
	message string
	// withDetail appends the upstream's own English reason when it has one the
	// customer can act on, such as the parameter it refused.
	withDetail bool
}

const (
	upstreamModerationMessage  = "The model provider's content filter refused this request. It checks the whole conversation, so rephrasing the flagged part or switching models usually helps."
	upstreamOurAccountMessage  = "This model's provider is unavailable because of an issue on our side, not with your account or balance. Try again later or switch models."
	upstreamTooLongMessage     = "This request is longer than the model's provider accepts. Shorten the conversation or lower max_tokens, then try again."
	upstreamUnavailableMessage = "This model's provider cannot serve it right now. Nothing was charged. Try again later or switch models."
	upstreamBusyMessage        = "This model's provider is busy or rate limited right now. Nothing was charged. Try again in a moment."
	upstreamTimeoutMessage     = "The model's provider stopped responding before finishing. Please try again."
	upstreamParameterMessage   = "The model's provider rejected one of this request's parameters. Remove unusual parameters and try again."
	upstreamGenericMessage     = "The model's provider could not complete this request. Please try again, or switch models."
)

// Ordered: the first rule with a marker in the text wins. Resellers wrap every
// state in one generic sentence and put the real cause after it, so a content
// filter comes first: a6api reports one as "请求参数不正确" (bad parameters)
// with DataInspectionFailed in its 上游说明.
var upstreamMessageRules = []upstreamMessageRule{
	{markers: []string{
		"inappropriate content", "datainspectionfailed", "sensitive words", "sensitive_words_detected",
		"sensitive information", "content policy", "content_policy", "content_filter", "content management policy",
		"triggering azure openai", "unsafe or sensitive content", "guardrail", "safe guard policy",
		"usage guidelines", "usage policy", "prohibited_content", "cyber_policy", "output contains sensitive",
		"this request contains content that is not allowed", "blocked by gemini's filters", "image_safety",
		"内容审计", "违反使用规定", "风险规则", "系统检测到输入或生成内容可能包含不安全或敏感内容", "内容不符合安全策略",
		"请求内容未通过安全检查", "当前会话被上游安全策略封锁", "提示词或参考图此前已被上游内容审核拒绝",
		"提示词安全审计拒绝了本次请求", "检测到该会话包含敏感信息", "我无法提供关于您提问内容的建议", "安全策略限制",
		"请求被策略拒绝", "内容安全策略拦截", "生成的图片可能违反", "未能通过内容安全校验",
	}, message: upstreamModerationMessage},
	// Our own balance, key or account at the provider. Without this a customer
	// reads "insufficient balance" as their own.
	{markers: []string{
		"可用额度不足", "您已超过输入 tokens 配额", "account quota is insufficient", "上游账户余额不足", "账号处于封禁状态",
		"insufficient balance", "no credits available", "may have insufficient balance", "insufficient free or premium credits",
		"免费点数不足", "预扣费额度失败", "failed to pre-consume quota", "当前商户余额不足", "insufficient user quota",
		"user quota is not enough", "用户额度不足", "免费请求额度已用完", "额度已用尽", "api key 无效",
		"上游认证失败、密钥无效或账号被限制", "账号或令牌状态不允许", "api key not found. please pass a valid api key",
		"api key not valid. please pass a valid api key", "incorrect api key provided", "invalid api key", "invalid_api_key",
		"无效的令牌", "no permission to access group",
	}, message: upstreamOurAccountMessage},
	{markers: []string{"超过了可处理范围", "该商家近期拒绝过与本次相近大小的请求"}, message: upstreamTooLongMessage},
	// Before the busy rule: "拒绝，服务暂时不可用" also contains "服务暂时不可用".
	// "No available channel ... under group" and the marketplace minimum name our
	// groups and pricing.
	{markers: []string{
		"拒绝，服务暂时不可用，请联系管理员", "暂时无法访问该商家的上游能力", "上调了价格", "未开放或找不到该模型",
		"该商家没有提供所请求的模型或接口", "fixed_merchant_marketplace_listing_unavailable", "该商家未上架或未开放本次请求的模型能力",
		"的价格尚未由管理员配置", "该商家渠道已暂停、下架或不存在", "固定商家的市场商品不可用", "请求的模型不存在或暂未开放",
		"当前权限不允许使用所请求的模型", "下不允许使用该协议", "的可用渠道不存在", "的可用管道不存在", "无可用渠道",
		"当前固定商家暂不可用", "固定商家当前不可用", "当前商家暂时不可用", "暂时无法连接该商家的上游服务",
		"no available channel for model", "no marketplace sellers currently meet the minimum", "below your minimum",
	}, message: upstreamUnavailableMessage},
	{markers: []string{
		"平台正在进行保护性限流", "该商家上游正在限流", "熔断冷却", "您固定的商家当前处于繁忙", "认证数据库降级队列已满",
		"cpu 使用率超过平台准入阈值", "平台当前没有找到满足", "请求过多、并发过高", "请求体内存保护已触发", "平台公共依赖暂时不可用",
		"持续失败，平台已暂停", "智能路由候选均请求失败", "所有回退分组均不可用", "负载已饱和", "该模型当前访问量过大",
		"请求暂时未能完成，请稍后重试", "当前模型服务暂不可用", "请等待其他对话生成完毕", "请求过于频繁", "当前访客资源不足",
		"并发上限", "总请求数限制", "上游返回频率限制", "并发容量已满", "号池暂无可用账号容量", "当前模型暂时无可用资源",
		"当前服务繁忙", "服务繁忙", "服务暂时不可用", "免费账号同时最多执行", "您的账户已达到速率限制", "目前请求量超限",
		"限流检查暂时不可用",
	}, message: upstreamBusyMessage},
	{markers: []string{"等待响应超时", "上游响应超时", "未接收到上游响应内容", "规定时间内没有返回有效响应", "智能路由流式响应中途失败"}, message: upstreamTimeoutMessage},
	{markers: []string{
		"请求参数不正确，请检查请求体", "请求未能完成，请检查请求参数", "限制小数点", "image_url格式错误", "当前模型或商家不支持请求中的能力",
		"上游渠道拒绝了图片请求", "号池上游拒绝了本次请求", "上游拒绝了本次请求的参数", "参数非法", "请求参数无效：",
		"缺少有效的 prompt", "未指定模型名称", "协议能力与本次请求不匹配",
	}, message: upstreamParameterMessage, withDetail: true},
	// A provider's own backend failure; its SQL stays out of the reply.
	{markers: []string{"database error:", "undefinedcolumn"}, message: upstreamGenericMessage},
}

var (
	upstreamASCIIRun  = regexp.MustCompile(`[A-Za-z][\x20-\x7E]{15,}`)
	upstreamRequestID = regexp.MustCompile(`(?i)\(?request[ _-]?id[:：]?\s*[\w-]+\)?`)
	// The innermost "message" of a JSON body the upstream wrapped its error in.
	upstreamJSONMessage = regexp.MustCompile(`"message"\s*:\s*"((?:[^"\\]|\\.)*)"`)
	// "max_tokens参数非法：限制数值范围[1,16384]", also behind an English "parameter is illegal".
	upstreamParamRange = regexp.MustCompile(`(?i)([a-z_]+)\s*(?:参数非法|parameter is illegal)[.。]?[：:]\s*限制数值范围\[([^\]]+)\]`)
	// A reseller masks its upstream's name to "***.***." in front of the error code.
	upstreamMaskedPrefix = regexp.MustCompile(`^(?:<\d{3}>\s*)?(?:\*+\.)*`)
	upstreamErrorCode    = regexp.MustCompile(`^[A-Z][A-Za-z]+(?:\.[A-Za-z]+)*: `)
	upstreamBareStatus   = regexp.MustCompile(`(?i)^(?:bad response status code|upstream|status code)\s*\d{3}$`)
)

// UpstreamUserMessage is the sentence to show the customer in place of an
// upstream's own error text, which is written for the upstream's users and is
// often in Chinese. Errors the gateway raised itself are left alone, and so is
// unmatched English text. Callers rewrite after logging, so the logs keep the
// upstream's exact words.
func UpstreamUserMessage(err *types.NewAPIError) (string, bool) {
	if err == nil || err.GetErrorType() == types.ErrorTypeNewAPIError {
		return "", false
	}
	text := err.Error()
	lower := strings.ToLower(text)
	for _, rule := range upstreamMessageRules {
		if !slices.ContainsFunc(rule.markers, func(marker string) bool { return strings.Contains(lower, marker) }) {
			continue
		}
		if rule.withDetail {
			return withUpstreamDetail(rule.message, text), true
		}
		return rule.message, true
	}
	if strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		return withUpstreamDetail(upstreamGenericMessage, text), true
	}
	return "", false
}

func withUpstreamDetail(message, upstreamText string) string {
	if detail := upstreamDetail(upstreamText); detail != "" {
		return message + " The provider said: " + detail
	}
	return message
}

// upstreamDetail is the upstream's own English reason, cut down to the clause a
// customer can act on, or "" when it has none worth showing. Resellers put it
// after 上游说明 or 原因; elsewhere it is the first English sentence of the text.
// Contact lines, links and request ids are dropped: they are the upstream's.
func upstreamDetail(msg string) string {
	if m := upstreamParamRange.FindStringSubmatch(msg); m != nil {
		return fmt.Sprintf("%s must be within [%s].", m[1], m[2])
	}
	if all := upstreamJSONMessage.FindAllStringSubmatch(msg, -1); len(all) > 0 {
		msg = all[len(all)-1][1]
	}
	msg = upstreamRequestID.ReplaceAllString(msg, "")
	text := msg
	for _, label := range []string{"上游说明：", "原因："} {
		if _, after, ok := strings.Cut(msg, label); ok && upstreamASCIIRun.MatchString(after) {
			text = after
			break
		}
	}
	detail := upstreamASCIIRun.FindString(upstreamMaskedPrefix.ReplaceAllString(strings.TrimSpace(text), ""))
	for _, stop := range []string{" Unusual bug?", " (request id", " request_id", "http://", "https://", " Email "} {
		detail, _, _ = strings.Cut(detail, stop)
	}
	detail = upstreamErrorCode.ReplaceAllString(strings.TrimSpace(detail), "")
	detail = strings.TrimRight(detail, " .,;:")
	if len(detail) < 12 || upstreamBareStatus.MatchString(detail) || strings.Contains(detail, "***") {
		return ""
	}
	if len(detail) > 200 {
		detail = strings.TrimSpace(detail[:200])
	}
	return detail + "."
}
