package runtime

import (
	"strings"

	"github.com/Tencent/WeKnora/internal/models"
	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/catalog"
	"github.com/Tencent/WeKnora/internal/models/providers"
	"github.com/Tencent/WeKnora/internal/types"
)

// registerForkProviders adds the vendors this fork ships on top of upstream's
// built-ins. They are registered here rather than in providers.Builtins() so
// the generated catalog (internal/models/catalog/data) stays identical to
// upstream: catalog.BuiltinModels panics for a vendor it has no data for.
func registerForkProviders(rt *Runtime) {
	rt.Register(providers.NewCodexProvider(), codexCatalog()...)
}

// codexContextWindow is the window Codex sessions are sized against. The
// subscription backend publishes no window of its own and codex-cli sizes
// gpt-5 family sessions at 272k, well under the API's 1M+, so history is
// compacted against the smaller figure.
const codexContextWindow = 272000

// codexThinkingLevels mirrors what the Codex client sends (see
// chat/codex_responses.go): the backend takes low…xhigh; "off" is sent as
// low because the effort cannot be switched off there, minimal folds onto
// low and max is not offered.
var codexThinkingLevels = api.ThinkingLevelMap{
	api.ReasoningOff:     api.Ptr("low"),
	api.ReasoningMinimal: api.Ptr("low"),
	api.ReasoningXHigh:   api.Ptr("xhigh"),
	api.ReasoningMax:     nil,
}

// codexCatalogSource documents the subscription models OpenAI's API catalog
// does not list (gpt-6.2-sol, gpt-6.1-terra, …): codex-cli's bundled catalog.
const codexCatalogSource = "https://github.com/openai/codex/blob/rust-v0.172.0/codex-rs/models-manager/models.json"

// codexFamilies are the OpenAI family rules the subscription catalog
// carries, so a model only the live list knows (gpt-5.4, gpt-6.3, …) still
// resolves as a reasoning vision model. A rule missing upstream gets a stub.
var codexFamilies = []struct{ match, name string }{
	{"gpt-6*", "GPT-6 family"},
	{"gpt-5*", "GPT-5 family"},
}

// codexCatalog derives the subscription catalog from OpenAI's reviewed
// metadata for the same models, so upstream catalog updates flow through.
func codexCatalog() []models.ModelSpec {
	byID := map[string]models.ModelSpec{}
	families := map[string]models.ModelSpec{}
	for _, m := range catalog.BuiltinModels(providers.OpenaiID) {
		if catalog.EntryType(m.Type) != types.ModelTypeKnowledgeQA {
			continue
		}
		if m.ID != "" {
			byID[strings.ToLower(m.ID)] = m
		} else if m.Match != "" {
			families[strings.ToLower(m.Match)] = m
		}
	}
	out := make([]models.ModelSpec, 0, len(providers.CodexModels)+len(codexFamilies))
	for _, id := range providers.CodexModels {
		m, ok := byID[id]
		if !ok {
			m = models.ModelSpec{ID: id, Reasoning: true, Input: []string{"text", "image"}, Source: codexCatalogSource}
		}
		out = append(out, codexEntry(m))
	}
	for _, f := range codexFamilies {
		rule, ok := families[f.match]
		if !ok {
			rule = models.ModelSpec{Name: f.name, Match: f.match, Reasoning: true,
				Input: []string{"text", "image"}, Source: codexCatalogSource}
		}
		out = append(out, codexEntry(rule))
	}
	return out
}

func codexEntry(m models.ModelSpec) models.ModelSpec {
	m.Type = ""
	m.API = api.APIOpenAIResponses
	// Subscription quota, not metered API pricing.
	m.Cost = nil
	// OpenAI's compat targets its Chat Completions entries; the Codex client
	// has its own fixed dialect (no sampling parameters, no output cap).
	m.Compat = nil
	m.ThinkingLevels = codexThinkingLevels
	if m.ContextWindow == 0 || m.ContextWindow > codexContextWindow {
		m.ContextWindow = codexContextWindow
	}
	return m
}
