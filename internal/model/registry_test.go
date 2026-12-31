package model

import (
	"testing"

	"github.com/cnjack/jcode/internal/config"
)

// TestLookupModel tests model lookup from the generated registry.
func TestLookupModel(t *testing.T) {
	r := NewModelRegistry()

	// Test a known provider/model (this assumes OpenAI exists in models.dev)
	prov, model, ok := r.LookupModel("openai", "gpt-4")
	if !ok {
		t.Skip("openai/gpt-4 not found in generated registry (models.dev may have changed)")
	}
	if prov == nil {
		t.Error("Expected provider to be non-nil")
	}
	if model == nil {
		t.Error("Expected model to be non-nil")
	}

	// Test non-existent provider
	_, _, ok = r.LookupModel("nonexistent", "model")
	if ok {
		t.Error("Expected lookup to fail for nonexistent provider")
	}
}

func TestGetModelContextLimit(t *testing.T) {
	r := NewModelRegistry()

	// This will skip if the model doesn't exist
	limit := r.GetModelContextLimit("openai", "gpt-4")
	if limit == 0 {
		t.Skip("openai/gpt-4 not found or has no context limit")
	}
	if limit < 0 {
		t.Errorf("Expected positive context limit, got %d", limit)
	}
}

func TestGetProviderAPI(t *testing.T) {
	r := NewModelRegistry()

	// Test a known provider
	api := r.GetProviderAPI("openai")
	if api == "" {
		t.Skip("openai not found in generated registry")
	}
	// Just verify it's a non-empty string
	if len(api) == 0 {
		t.Error("Expected non-empty API URL")
	}
}

func TestListProviderModels(t *testing.T) {
	r := NewModelRegistry()

	// Test listing all models for a provider
	models := r.ListProviderModels("openai", false)
	if len(models) == 0 {
		t.Skip("openai not found or has no models")
	}

	// Test that toolCallOnly filter works
	toolCallModels := r.ListProviderModels("openai", true)
	if len(toolCallModels) > len(models) {
		t.Error("toolCallOnly filter should not return more models than unfiltered")
	}
}

func TestHasProvider(t *testing.T) {
	r := NewModelRegistry()

	// Test with a likely provider
	if !r.HasProvider("openai") {
		t.Skip("openai not found in generated registry")
	}

	// Test with non-existent provider
	if r.HasProvider("definitely-not-a-real-provider-123") {
		t.Error("Expected HasProvider to return false for non-existent provider")
	}
}

func TestMergeConfigProvidersInheritsGrokFamilyImageSupport(t *testing.T) {
	registry := NewModelRegistryWithConfig(&config.Config{
		Providers: map[string]*config.ProviderConfig{
			"xai": {
				CustomModels: []config.CustomModelConfig{{
					ID: "grok-4.6", Name: "Grok 4.6", ToolCall: true, Managed: true,
				}},
			},
		},
	})
	_, got, ok := registry.LookupModel("xai", "grok-4.6")
	if !ok || got == nil {
		t.Fatal("managed grok-4.6 was not merged")
	}
	if !got.Attachment || !got.SupportsImageInput() {
		t.Fatalf("grok-4.6 should inherit grok-4.5 image support: %#v", got)
	}
	if !got.Reasoning || got.Limit == nil || got.Limit.Context <= 0 {
		t.Fatalf("grok-4.6 should inherit grok-4.5 reasoning/context: %#v", got)
	}
}

func TestRelatedRegistryModelDoesNotMatchImagineIDs(t *testing.T) {
	provider := NewModelRegistry().GetProvider("xai")
	if RelatedRegistryModel(provider, "grok-imagine-image") != nil {
		t.Fatal("image-generation ids must not inherit chat-family metadata")
	}
	related := RelatedRegistryModel(provider, "grok-4.6")
	if related == nil || related.ID != "grok-4.5" {
		t.Fatalf("related grok-4.6 = %#v", related)
	}
}

func TestRelatedRegistryModelIgnoresLiveCustomSiblings(t *testing.T) {
	registry := NewModelRegistry()
	provider := registry.GetProvider("xai")
	if provider == nil {
		t.Fatal("xai missing")
	}
	provider.Models["grok-4.7"] = &RegistryModel{
		ID: "grok-4.7", Name: "Custom Grok 4.7", DefaultEnabled: true,
	}
	related := RelatedRegistryModel(provider, "grok-4.6")
	if related == nil || related.ID != "grok-4.5" {
		t.Fatalf("related grok-4.6 should stay on baked-in grok-4.5, got %#v", related)
	}
}

func TestRelatedBakedInModelPicksClosestEnabledSibling(t *testing.T) {
	models := map[string]*RegistryModel{
		"grok-4.1": {ID: "grok-4.1", DefaultEnabled: true},
		"grok-4.5": {ID: "grok-4.5", DefaultEnabled: true},
		"grok-4.8": {ID: "grok-4.8", DefaultEnabled: false},
	}
	got := relatedBakedInModel(models, "grok-4.6")
	if got == nil || got.ID != "grok-4.5" {
		t.Fatalf("closest sibling for grok-4.6 = %#v", got)
	}

	models["grok-4.5-preview"] = &RegistryModel{ID: "grok-4.5-preview", DefaultEnabled: true}
	got = relatedBakedInModel(models, "grok-4.5-new")
	if got == nil || got.ID != "grok-4.5" {
		t.Fatalf("tied versions should pick lexicographically first enabled id, got %#v", got)
	}
}

func TestMergeConfigProvidersCopiesModalitiesWhenLiveAttachmentIsSet(t *testing.T) {
	registry := NewModelRegistryWithConfig(&config.Config{
		Providers: map[string]*config.ProviderConfig{
			"xai": {
				CustomModels: []config.CustomModelConfig{{
					ID: "grok-4.6", Name: "Grok 4.6", ToolCall: true, Managed: true, Attachment: true,
				}},
			},
		},
	})
	_, got, ok := registry.LookupModel("xai", "grok-4.6")
	if !ok || got == nil {
		t.Fatal("managed grok-4.6 was not merged")
	}
	if !got.Attachment || !got.SupportsImageInput() {
		t.Fatalf("live attachment should still copy related modalities: %#v", got)
	}
}

// TestRetiredModelsStayRemoved guards the retiredModels map: a retired ID must
// not resolve from the generated registry even though models.dev may still ship
// it in the snapshot, and the offline fallback must forget it too.
func TestRetiredModelsStayRemoved(t *testing.T) {
	reg := NewModelRegistry()
	for provID, models := range retiredModels {
		for modelID := range models {
			if got := lookupStaticModel(provID, modelID); got != nil {
				t.Errorf("static lookup for retired %s/%s returned %s", provID, modelID, got.ID)
			}
			if prov, m, ok := reg.LookupModel(provID, modelID); ok {
				t.Errorf("retired model %s/%s still resolves (provider=%v model=%v)", provID, modelID, prov != nil, m != nil)
			}
		}
	}
	if _, ok := knownModels["deepseek-v4-flash"]; ok {
		t.Error("retired deepseek-v4-flash is still in the knownModels fallback")
	}
}

func TestRetiredIdentifierCannotSelectNewVariant(t *testing.T) {
	const provider, retired = "alibaba-cn", "deepseek-v4-flash"
	const variant = retired + "-future"
	reg := NewModelRegistry()
	models := reg.GetProvider(provider).Models
	models[variant] = &RegistryModel{ID: variant}
	if _, got, ok := reg.LookupModel(provider, retired); ok || got != nil {
		t.Fatalf("retired ID resolved to %+v", got)
	}
	if _, got, ok := reg.LookupModel(provider, variant); !ok || got.ID != variant {
		t.Fatal("an explicit non-retired ID must still work")
	}
	// A user may still have an exact model of this name on their own endpoint.
	reg.MergeConfigProviders(map[string]*config.ProviderConfig{
		provider: {CustomModels: []config.CustomModelConfig{{ID: retired, Name: "Custom"}}},
	})
	if _, got, ok := reg.LookupModel(provider, retired); !ok || got.Name != "Custom" {
		t.Fatal("the explicitly configured model must take precedence over fallback rules")
	}
}

func TestTencentCodingPlanDefault(t *testing.T) {
	reg := NewModelRegistry()
	if got := reg.PickDefaultModel("tencent-coding-plan"); got != "tc-code-latest" {
		t.Fatalf("first-run model = %q, want tc-code-latest", got)
	}
}

// TestEveryBuiltinProviderHasRecommendedModel enforces the 2026-10-18 curation
// policy: every provider jcode ships a catalog for must star at least one
// current mainline model, so first-run setup never falls back to an arbitrary
// unstarred entry (and a new models.dev provider cannot slip in uncurated).
func TestEveryBuiltinProviderHasRecommendedModel(t *testing.T) {
	reg := NewModelRegistry()
	for _, provID := range reg.providerOrder {
		prov := reg.GetProvider(provID)
		if prov == nil || len(prov.Models) == 0 {
			continue
		}
		found := false
		for _, m := range prov.Models {
			if m.Recommended {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("provider %s has no Recommended model", provID)
		}
	}
}
