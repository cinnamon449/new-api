package service

import (
	"slices"
	"strconv"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
)

// InterAPI resells upstream providers, and whatever a provider adds to a
// response beyond the OpenAI shape tells the customer who served the request
// and what it cost us: a Set-Cookie for the provider's domain, SI's x-si-*
// headers and usage.buyer_cost_micro, InferHub's x-inferhub-* headers,
// usage.cost and pool-prefixed model names, a6api's usage.credit. The
// functions below keep only what an OpenAI client needs (FORK_MAINTENANCE.md,
// "Hiding the provider in responses").

// customerVisibleUpstreamHeaders are the only provider response headers that
// reach the customer. Rate limits, request ids, cookies and the provider's own
// security headers describe the provider's account, not the customer's.
var customerVisibleUpstreamHeaders = []string{
	"Content-Type",
	"Content-Encoding",
	"Content-Disposition",
	// Codex's protocol state, which Codex clients send back.
	"X-Reasoning-Included",
	"X-Codex-Turn-State",
}

func isCustomerVisibleUpstreamHeader(name string) bool {
	return slices.ContainsFunc(customerVisibleUpstreamHeaders, func(allowed string) bool {
		return strings.EqualFold(allowed, name)
	})
}

var (
	// The top level keeps every field except these and any vendor extension
	// with the x_ prefix (Groq's x_groq): providers add legitimate fields
	// there (citations, search_results, obfuscation) that an allowlist would
	// drop without anyone noticing. provider names the seller (OpenRouter
	// style) and p is InferHub's padding.
	providerCompletionFields = []string{"provider", "p"}
	// usage stays an allowlist: every cost leak was there (cost,
	// buyer_cost_micro, credit), and a new one must not slip through.
	chatUsageFields = []string{"prompt_tokens", "completion_tokens", "total_tokens", "prompt_tokens_details", "completion_tokens_details"}
	chatErrorFields = []string{"message", "type", "param", "code"}
)

// CustomerChatCompletion rewrites a chat or text completion, or one chunk of a
// streamed one, into what the customer may see: no fields that name the
// provider, the model they asked for, usage without the provider's price, and
// choices without the leftovers that break clients such as JanitorAI. Billing reads
// the provider's original; only the copy sent to the customer is rewritten.
// Other formats and endpoints, and text that is not a JSON object, are
// returned unchanged.
func CustomerChatCompletion(info *relaycommon.RelayInfo, data string) string {
	if info == nil || info.RelayFormat != types.RelayFormatOpenAI ||
		(info.RelayMode != relayconstant.RelayModeChatCompletions && info.RelayMode != relayconstant.RelayModeCompletions) {
		return data
	}
	root := ojson.Parse(data)
	if !root.IsObject() {
		return data
	}
	var drop []string
	set := map[string]any{}
	for key := range root.Map() {
		if slices.Contains(providerCompletionFields, key) || strings.HasPrefix(strings.ToLower(key), "x_") {
			drop = append(drop, ojson.Escape(key))
		}
	}
	for key := range root.Get("usage").Map() {
		if !slices.Contains(chatUsageFields, key) {
			drop = append(drop, "usage."+ojson.Escape(key))
		}
	}
	// An error in the middle of a stream: OpenAI's fields, with hosts masked.
	streamError := root.Get("error")
	for key := range streamError.Map() {
		if !slices.Contains(chatErrorFields, key) {
			drop = append(drop, "error."+ojson.Escape(key))
		}
	}
	if message := streamError.Get("message"); message.Type == ojson.String {
		set["error.message"] = common.MaskSensitiveInfo(message.String())
	}
	if streamError.Type == ojson.String {
		set["error"] = common.MaskSensitiveInfo(streamError.String())
	}
	if model := root.Get("model"); model.Exists() && info.OriginModelName != "" && model.String() != info.OriginModelName {
		set["model"] = info.OriginModelName
	}

	// The choice repairs are adapted from UnoRouter's fork of new-api
	// (github.com/unorouter/new-api, normalizeStreamChoices in
	// relay/channel/openai/relay-openai.go, AGPL-3.0).
	for i, choice := range root.Get("choices").Array() {
		prefix := "choices." + strconv.Itoa(i) + "."
		// A seller's report on the route it took (InferHub).
		if choice.Get("response_error").Exists() {
			drop = append(drop, prefix+"response_error")
		}
		// a6api sends finish_reason "" until the last chunk; clients that test
		// for null read it as finished.
		if finish := choice.Get("finish_reason"); finish.Type == ojson.String && finish.String() == "" {
			set[prefix+"finish_reason"] = nil
		}
		for _, part := range []string{"message", "delta"} {
			message := choice.Get(part)
			if !message.IsObject() {
				continue
			}
			path := prefix + part + "."
			// An empty legacy function_call on a text reply (a6api's last chunk).
			if call := message.Get("function_call"); call.Exists() && call.Get("name").String() == "" && call.Get("arguments").String() == "" {
				drop = append(drop, path+"function_call")
			}
			if calls := message.Get("tool_calls"); calls.IsArray() && len(calls.Array()) == 0 {
				drop = append(drop, path+"tool_calls")
			}
			if message.Get("extra_fields").Exists() {
				drop = append(drop, path+"extra_fields")
			}
		}
		if choice.Get("delta.index").Exists() {
			drop = append(drop, prefix+"delta.index")
		}
		// A Mistral-hosted seller streams typed parts in delta.content on high
		// reasoning; clients that treat content as a string crash on the array
		// ("n.map is not a function"). Text parts become content and thinking
		// parts reasoning_content.
		content := choice.Get("delta.content")
		if !content.IsArray() {
			continue
		}
		var text, thinking strings.Builder
		for _, contentPart := range content.Array() {
			switch contentPart.Get("type").String() {
			case "text":
				text.WriteString(contentPart.Get("text").String())
			case "thinking":
				inner := contentPart.Get("thinking")
				if !inner.IsArray() {
					thinking.WriteString(inner.String())
					continue
				}
				for _, piece := range inner.Array() {
					thinking.WriteString(piece.Get("text").String())
				}
			}
		}
		set[prefix+"delta.content"] = text.String()
		if thinking.Len() > 0 {
			set[prefix+"delta.reasoning_content"] = choice.Get("delta.reasoning_content").String() + thinking.String()
		}
	}
	if len(drop) == 0 && len(set) == 0 {
		return data
	}

	doc := ojson.NewDocString(data)
	for _, path := range drop {
		if err := doc.Delete(path); err != nil {
			common.SysError(common.LogText("failed to clean a provider response: %s", err.Error()))
			return data
		}
	}
	for path, value := range set {
		if err := doc.Set(path, value); err != nil {
			common.SysError(common.LogText("failed to clean a provider response: %s", err.Error()))
			return data
		}
	}
	return doc.String()
}

// presentRequestedModel names the model the customer asked for in an OpenAI
// chat response that is about to be converted to another format, so a mapped
// upstream name (an InferHub pool/model) does not reach the customer.
func presentRequestedModel(info *relaycommon.RelayInfo, response any) {
	if info == nil || info.OriginModelName == "" {
		return
	}
	switch response := response.(type) {
	case *dto.OpenAITextResponse:
		response.Model = info.OriginModelName
	case *dto.ChatCompletionsStreamResponse:
		response.Model = info.OriginModelName
	}
}
