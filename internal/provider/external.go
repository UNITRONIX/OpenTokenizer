package provider

import "strings"

// newExternal builds a provider for an out-of-process plugin. The plugin
// contract is an OpenAI-compatible HTTP API rooted at <url>/v1:
//
//	GET  <url>/v1/models            -> {"object":"list","data":[{"id":"..."}]}
//	POST <url>/v1/chat/completions  -> OpenAI chat completions, streaming SSE
//
// Because the contract is plain OpenAI-compatible, a plugin can be written in
// any language without an SDK. See docs/PLUGINS.md.
func newExternal(name, baseURL, apiKey string, headers map[string]string) *openAICompat {
	return newOpenAICompatible(name, strings.TrimRight(baseURL, "/")+"/v1", apiKey, headers)
}
