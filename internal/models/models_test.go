package models

import (
	"errors"
	"strings"
	"testing"

	"github.com/jeefy/convergence/internal/config"
)

func TestResolve_defaultsForEveryProvider(t *testing.T) {
	want := map[config.ProviderType][3]string{
		config.ProviderCopilot: {"copilot/claude-haiku-5.5", "copilot/claude-sonnet-5.5", "copilot/claude-opus-5.5"},
		config.ProviderDirect:  {"anthropic/claude-haiku-5-5", "anthropic/claude-sonnet-5-5", "anthropic/claude-opus-5-5"},
		config.ProviderOllama:  {"ollama/qwen2.5-coder:7b", "ollama/qwen2.5-coder:14b", "ollama/qwen2.5-coder:32b"},
	}
	for p, w := range want {
		r, err := Resolve(p, nil)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if len(r.Models) != 3 {
			t.Fatalf("%s: %d models", p, len(r.Models))
		}
		for i, m := range r.Models {
			if got := m.UpstreamProvider + "/" + m.UpstreamModel; got != w[i] {
				t.Errorf("%s[%d] = %s, want %s", p, i, got, w[i])
			}
			if m.PromptTokens <= 0 {
				t.Errorf("%s: zero prompt tokens", m.PinballName)
			}
		}
		if r.Tiers[TierLight][0] != "claude-haiku-5.5" || r.Tiers[TierHeavy][0] != "claude-opus-5.5" || r.Fallback != "claude-sonnet-5.5" {
			t.Errorf("%s: bad tiers %v fallback %s", p, r.Tiers, r.Fallback)
		}
	}
}

func TestResolve_overrideWinsAndDirectFamilies(t *testing.T) {
	o := Overrides{
		"direct": {"claude-haiku-5.5": "openai:gpt-6-luna", "claude-opus-5.5": "ollama:deepseek-r1:70b"},
		"ollama": {"claude-opus-5.5": "llama3.3:70b", "claude-haiku-5.5": "openai:gpt-4o-mini"},
	}
	r, err := Resolve(config.ProviderDirect, &o)
	if err != nil {
		t.Fatal(err)
	}
	if m := r.Models[0]; m.UpstreamProvider != UpstreamOpenAI || m.UpstreamModel != "gpt-6-luna" {
		t.Errorf("override ignored: %+v", m)
	}
	if m := r.Models[2]; m.UpstreamProvider != UpstreamOllama || m.UpstreamModel != "deepseek-r1:70b" {
		t.Errorf("ollama mix in direct ignored: %+v", m)
	}
	if !r.UsesFamily("openai") || !r.UsesFamily("anthropic") || !r.UsesFamily("ollama") {
		t.Error("UsesFamily wrong")
	}
	r, _ = Resolve(config.ProviderOllama, &o)
	if r.Models[2].UpstreamModel != "llama3.3:70b" {
		t.Errorf("ollama override ignored: %+v", r.Models[2])
	}
	if r.Models[0].UpstreamProvider != UpstreamOpenAI {
		t.Errorf("openai mix in ollama ignored: %+v", r.Models[0])
	}
}

func TestResolve_rejectsBadOverrides(t *testing.T) {
	cases := map[string]Overrides{
		"gemini provider": {"gemini": {"claude-haiku-5.5": "x"}},
		"unknown model":   {"copilot": {"nope": "x"}},
		"gemini family":   {"direct": {"claude-haiku-5.5": "gemini:flash"}},
		"empty upstream":  {"copilot": {"claude-haiku-5.5": " "}},
	}
	for name, o := range cases {
		if _, err := Resolve(config.ProviderCopilot, &o); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestBuild_missingMappingNamesTheModels(t *testing.T) {
	_, err := build(config.ProviderCopilot, pool, map[string]string{"claude-haiku-5.5": "x"})
	var me *MissingMappingError
	if !errors.As(err, &me) || strings.Join(me.Missing, ",") != "claude-sonnet-5.5,claude-opus-5.5" {
		t.Fatalf("got %v", err)
	}
}

func TestFromConfigAndStarterRoundTrip(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = config.ProviderOllama
	cfg.OllamaModelLight = "tiny:1b"
	r, err := ForConfig(cfg, t.TempDir())
	if err != nil || r.Models[0].UpstreamModel != "tiny:1b" {
		t.Fatalf("%v %+v", err, r)
	}
	// the starter file is all comments: parses to empty overrides
	o, err := ParseOverrides([]byte(StarterFile()))
	if err != nil || len(o) != 0 {
		t.Fatalf("starter: %v %v", err, o)
	}
}

func TestPinballBlock(t *testing.T) {
	good := []byte("copilot:\n  claude-haiku-5.5: x\npinball:\n  thresholds: {standard: 2}\n  scoring: {tools: 0, long_chars: 100}\n")
	if _, err := ParseOverrides(good); err != nil {
		t.Fatal(err)
	}
	p, err := ParsePinball(good)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := Resolve(config.ProviderCopilot, nil)
	if err := r.ApplyPinball(p); err != nil {
		t.Fatal(err)
	}
	if r.Thresholds.Standard != 2 || r.Thresholds.Heavy != 3 || r.Scoring["tools"] != 0 {
		t.Errorf("not applied: %+v %v", r.Thresholds, r.Scoring)
	}
	if got := strings.Join(r.ScoringLines(), ","); got != "long_chars: 100,tools: 0" {
		t.Errorf("lines %q", got)
	}
	if p, err := ParsePinball([]byte("copilot: {}\n")); p != nil || err != nil {
		t.Errorf("absent block: %v %v", p, err)
	}
	for name, y := range map[string]string{
		"unknown scoring": "pinball:\n  scoring: {nope: 1}\n",
		"unknown block":   "pinball:\n  extra: 1\n",
		"unknown thresh":  "pinball:\n  thresholds: {light: 1}\n",
		"typo":            "pinball:\n  scoring: {tools: x}\n",
	} {
		if _, err := ParsePinball([]byte(y)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	for name, y := range map[string]string{
		"order":     "pinball:\n  thresholds: {standard: 3}\n",
		"long":      "pinball:\n  scoring: {very_long_chars: 100}\n",
		"neg short": "pinball:\n  scoring: {short_chars: -1}\n",
	} {
		p, err := ParsePinball([]byte(y))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r, _ := Resolve(config.ProviderCopilot, nil)
		if r.ApplyPinball(p) == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestPassthroughBlock(t *testing.T) {
	good := []byte("passthrough:\n  glm-5.2: {provider: ollama, model: glm-5.2}\n  fable: {provider: copilot, model: claude-fable-5}\n")
	if _, err := ParseOverrides(good); err != nil {
		t.Fatal(err)
	}
	p, err := ParsePassthrough(good)
	if err != nil || len(p) != 2 || p[0].Name != "fable" || p[1].Provider != "ollama" {
		t.Fatalf("%v %+v", err, p)
	}
	r, _ := Resolve(config.ProviderCopilot, nil)
	if r.UsesFamily("ollama") {
		t.Fatal("ollama unexpectedly used")
	}
	r.Passthrough = p
	if !r.UsesFamily("ollama") {
		t.Error("UsesFamily ignores passthrough")
	}
	for name, y := range map[string]string{
		"collision":    "passthrough:\n  auto: {provider: copilot, model: x}\n",
		"pinball-pfx":  "passthrough:\n  pinball-x: {provider: copilot, model: x}\n",
		"bad provider": "passthrough:\n  a: {provider: gemini, model: x}\n",
		"empty model":  "passthrough:\n  a: {provider: copilot, model: ' '}\n",
		"unknown key":  "passthrough:\n  a: {provider: copilot, model: x, foo: 1}\n",
	} {
		if _, err := ParsePassthrough([]byte(y)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestResolvedTierHelpers(t *testing.T) {
	r := &Resolved{Tiers: map[Tier][]string{Tier("light"): {"a", "b"}}}
	if r.TierModel("light") != "a" || r.TierModel("heavy") != "" {
		t.Errorf("TierModel wrong")
	}
	if r.TierList("light") != "a, b" || r.TierList("heavy") != "" {
		t.Errorf("TierList wrong")
	}
	e := &MissingMappingError{Provider: "copilot", Missing: []string{"x", "y"}}
	if !strings.Contains(e.Error(), "x, y") {
		t.Errorf("Error(): %s", e)
	}
}

func TestPassthroughEndpointValidation(t *testing.T) {
	for _, y := range []string{
		"passthrough:\n  a: {provider: ollama, model: m, api_key_env: sk-abc123}\n",
		"passthrough:\n  a: {provider: ollama, model: m, api_key_env: OPENAI_API_KEY}\n",
		"passthrough:\n  a: {provider: ollama, model: m, base_url: ollama.com}\n",
		"passthrough:\n  a: {provider: copilot, model: m, base_url: 'https://x'}\n",
		"passthrough:\n  a: {provider: anthropic, model: m, auth: oauth}\n",
		"passthrough:\n  a: {provider: openai, model: m, api_key_env: K, auth: oauth}\n",
		"passthrough:\n  a: {provider: anthropic, model: m, api_key_env: K, auth: basic}\n",
	} {
		if _, err := ParsePassthrough([]byte(y)); err == nil {
			t.Errorf("want error for %q", y)
		}
	}
}

func TestPinballKeywordsAndContextScoring(t *testing.T) {
	y := []byte("pinball:\n  scoring: {large_context_tokens: 60000, very_large_context_tokens: 120000}\n  heavy_keywords: [refactor, \"root cause\"]\n  light_keywords: [titel]\n")
	p, err := ParsePinball(y)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := Resolve(config.ProviderCopilot, nil)
	if err := r.ApplyPinball(p); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.HeavyKeywordLines(), ","); got != `- "refactor",- "root cause"` {
		t.Errorf("heavy lines %q", got)
	}
	if got := strings.Join(r.LightKeywordLines(), ","); got != `- "titel"` {
		t.Errorf("light lines %q", got)
	}
	if got := strings.Join(r.ScoringLines(), ","); got != "large_context_tokens: 60000,very_large_context_tokens: 120000" {
		t.Errorf("scoring lines %q", got)
	}
	// unset keeps pinball's defaults; [] turns the signal off
	p, err = ParsePinball([]byte("pinball:\n  light_keywords: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	r, _ = Resolve(config.ProviderCopilot, nil)
	if err := r.ApplyPinball(p); err != nil {
		t.Fatal(err)
	}
	if got := r.HeavyKeywordLines(); len(got) != len(heavyKeywords) || got[0] != `- "architecture"` {
		t.Errorf("unset heavy_keywords must keep the defaults, got %q", got)
	}
	if got := r.LightKeywordLines(); len(got) != 0 {
		t.Errorf("light_keywords: [] must render no keywords, got %q", got)
	}
	for name, bad := range map[string]string{
		"zero cutoff":    "pinball:\n  scoring: {large_context_tokens: 0}\n",
		"very < large":   "pinball:\n  scoring: {large_context_tokens: 100, very_large_context_tokens: 50}\n",
		"very w/o large": "pinball:\n  scoring: {very_large_context_tokens: 50}\n",
	} {
		p, err := ParsePinball([]byte(bad))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r, _ := Resolve(config.ProviderCopilot, nil)
		if r.ApplyPinball(p) == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestPinballStickyAndWrappedUserMessages(t *testing.T) {
	apply := func(y string) (*Resolved, error) {
		p, err := ParsePinball([]byte(y))
		if err != nil {
			return nil, err
		}
		r, _ := Resolve(config.ProviderCopilot, nil)
		return r, r.ApplyPinball(p)
	}
	r, err := apply("pinball:\n  sticky: {sessions: 500}\n  wrapped_user_messages:\n    - {prefix: \"<skill>\", instruction_markers: [\"Task:\"], instruction_end: \"</skill>\"}\n")
	if err != nil {
		t.Fatal(err)
	}
	if r.Sticky == nil || r.Sticky.Sessions != 500 || r.Sticky.TTLSeconds != 3600 {
		t.Errorf("sticky = %+v, want sessions 500 and the default ttl 3600", r.Sticky)
	}
	want := `- {"prefix":"<skill>","instruction_markers":["Task:"],"instruction_end":"</skill>"}`
	if got := r.WrappedLines(); len(got) != 1 || got[0] != want {
		t.Errorf("wrapped lines %q, want %q", got, want)
	}
	// unset renders nothing
	if r, err = apply("pinball:\n  thresholds: {standard: 1}\n"); err != nil || r.Sticky != nil || len(r.WrappedLines()) != 0 {
		t.Errorf("unset must render nothing: %v %+v", err, r)
	}
	for _, bad := range []string{
		"pinball:\n  sticky: {sessions: 0}\n",
		"pinball:\n  sticky: {sessions: 5, ttl_seconds: -1}\n",
		"pinball:\n  sticky: {ttl_seconds: 60}\n",
		"pinball:\n  wrapped_user_messages: [{prefix: \"\"}]\n",
		"pinball:\n  sticky: {sessions: 5, ttl: 60}\n",
		"pinball:\n  wrapped_user_messages: [{prefix: x, marker: y}]\n",
	} {
		if _, err := apply(bad); err == nil {
			t.Errorf("expected an error for %q", bad)
		}
	}
}

func TestPassthroughRejectsUnsafeName(t *testing.T) {
	for _, n := range []string{`"x'y"`, `"a b"`, `"-x"`} {
		if _, err := ParsePassthrough([]byte("passthrough:\n  " + n + ": {provider: copilot, model: m}\n")); err == nil {
			t.Errorf("want error for name %s", n)
		}
	}
	if _, err := ParsePassthrough([]byte("passthrough:\n  glm-5.2:cloud: {provider: copilot, model: m}\n")); err != nil {
		t.Errorf("valid name rejected: %v", err)
	}
}

func TestOAuthBetaCEL(t *testing.T) {
	r := &Resolved{Passthrough: []Passthrough{{Name: "k", Provider: UpstreamAnthropic}}}
	if r.OAuthBetaCEL() != "" {
		t.Error("no oauth entries: want empty expression")
	}
	r.Passthrough = append(r.Passthrough, Passthrough{Name: "claude-a", Provider: UpstreamAnthropic, Auth: AuthOAuth})
	got := r.OAuthBetaCEL()
	if !strings.HasPrefix(got, `json(request.body).model in ["claude-a"] ? `) || strings.Contains(got, `"k"`) || strings.Contains(got, "'") {
		t.Errorf("unexpected CEL: %s", got)
	}
}

func TestParseImages(t *testing.T) {
	got, err := ParseImages([]byte("images: [gpt-image-2.5-flare]\n"))
	if err != nil || len(got) != 1 || got[0] != "gpt-image-2.5-flare" {
		t.Fatalf("%v %v", err, got)
	}
	if _, err := ParseOverrides([]byte("images: [x]\n")); err != nil {
		t.Errorf("images must not be read as a provider override: %v", err)
	}
	if got, err := ParseImages(nil); err != nil || got != nil {
		t.Errorf("absent: %v %v", err, got)
	}
	for _, y := range []string{"images: [auto]\n", "images: [pinball-x]\n", "images: ['a b']\n"} {
		if _, err := ParseImages([]byte(y)); err == nil {
			t.Errorf("want error for %q", y)
		}
	}
}
