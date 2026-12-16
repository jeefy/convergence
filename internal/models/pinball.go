package models

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/jeefy/convergence/internal/config"
)

// Pinball is the optional `pinball:` block of models.yaml: overrides for
// pinball's thresholds and scoring (pinball 0.10.0 schema). Unset keys keep
// pinball's own defaults.
type Pinball struct {
	Models     PoolEntries `yaml:"models"`
	Thresholds struct {
		Standard *int `yaml:"standard"`
		Heavy    *int `yaml:"heavy"`
	} `yaml:"thresholds"`
	Scoring map[string]int `yaml:"scoring"`
	// Keyword lists replace pinball's defaults when set; `[]` turns that signal off.
	HeavyKeywords *[]string `yaml:"heavy_keywords"`
	LightKeywords *[]string `yaml:"light_keywords"`
	// NormalizeReasoningEffort: see Resolved.NormalizeReasoningEffort.
	NormalizeReasoningEffort bool `yaml:"normalize_reasoning_effort"`
	// Sticky keeps a conversation on its tier and model (pinball 0.9.0+).
	Sticky *Sticky `yaml:"sticky"`
	// WrappedUserMessages marks user messages that are mostly client scaffolding.
	WrappedUserMessages []WrappedUserMessage `yaml:"wrapped_user_messages"`
}

type PoolEntry struct {
	Name         string
	Tier         Tier
	Provider     string
	Model        string
	PromptTokens int
	Primary      bool
}

type PoolEntries []PoolEntry

type poolEntryYAML struct {
	Tier         string `yaml:"tier"`
	Provider     string `yaml:"provider"`
	Model        string `yaml:"model"`
	PromptTokens *int   `yaml:"prompt_tokens"`
	Primary      bool   `yaml:"primary"`
}

func (pe *PoolEntries) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("models must be a mapping")
	}
	seen := map[string]bool{}
	out := make([]PoolEntry, 0, len(value.Content)/2)
	for i := 0; i+1 < len(value.Content); i += 2 {
		name := value.Content[i].Value
		if seen[name] {
			return fmt.Errorf("models.%s: duplicate entry", name)
		}
		seen[name] = true
		b, err := yaml.Marshal(value.Content[i+1])
		if err != nil {
			return err
		}
		var e poolEntryYAML
		dec := yaml.NewDecoder(strings.NewReader(string(b)))
		dec.KnownFields(true)
		if err := dec.Decode(&e); err != nil {
			return fmt.Errorf("models.%s: %w", name, err)
		}
		tokens := 0
		if e.PromptTokens != nil {
			if *e.PromptTokens <= 0 {
				return fmt.Errorf("models.%s: prompt_tokens must be greater than 0", name)
			}
			tokens = *e.PromptTokens
		}
		out = append(out, PoolEntry{
			Name:         name,
			Tier:         Tier(strings.TrimSpace(e.Tier)),
			Provider:     strings.TrimSpace(e.Provider),
			Model:        strings.TrimSpace(e.Model),
			PromptTokens: tokens,
			Primary:      e.Primary,
		})
	}
	*pe = out
	return nil
}

// Sticky mirrors pinball's `sticky` block.
type Sticky struct {
	Sessions   int `yaml:"sessions" json:"sessions"`
	TTLSeconds int `yaml:"ttl_seconds" json:"ttl_seconds"`
}

// WrappedUserMessage mirrors pinball's `wrapped_user_messages` items.
type WrappedUserMessage struct {
	Prefix             string   `yaml:"prefix" json:"prefix"`
	InstructionMarkers []string `yaml:"instruction_markers,omitempty" json:"instruction_markers,omitempty"`
	InstructionEnd     string   `yaml:"instruction_end,omitempty" json:"instruction_end,omitempty"`
}

// scoringDefaults are pinball's defaults; only used to validate cutoff order.
var scoringDefaults = map[string]int{
	"code": 1, "heavy_keyword": 1, "max_heavy_keywords": 2, "light_keyword": -1,
	"long_chars": 4000, "long": 1, "very_long_chars": 12000, "very_long": 2,
	"short_chars": 160, "short": -1, "tools": 1, "effort_high": 2, "effort_low": -1,
	"small_output_tokens": 512, "small_output": -1, "structured": -1,
	// Context-size signal (pinball 0.7.5+): the *_tokens cutoffs are unset (signal off) by default.
	"large_context_tokens": 0, "large_context": 1, "very_large_context_tokens": 0, "very_large_context": 2,
	// Output cap below which a request is served on standard, not heavy (pinball 0.10.0+); 0 = off.
	"heavy_min_output_tokens": 4096,
}

// ParsePinball extracts the `pinball:` block from models.yaml content.
// Unknown keys inside it are errors.
func ParsePinball(data []byte) (*Pinball, error) {
	var f struct {
		Pinball yaml.Node `yaml:"pinball"`
	}
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parsing models.yaml: %w", err)
	}
	if f.Pinball.IsZero() {
		return nil, nil
	}
	var p Pinball
	b, _ := yaml.Marshal(&f.Pinball)
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("models.yaml: pinball: %w", err)
	}
	var unknown []string
	for k := range p.Scoring {
		if _, ok := scoringDefaults[k]; !ok {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("models.yaml: pinball.scoring: unknown key(s) %s", strings.Join(unknown, ", "))
	}
	return &p, nil
}

// ApplyPinball layers p (may be nil) onto r and validates the result.
func (r *Resolved) ApplyPinball(p *Pinball) error {
	if p == nil {
		return nil
	}
	if v := p.Thresholds.Standard; v != nil {
		r.Thresholds.Standard = *v
	}
	if v := p.Thresholds.Heavy; v != nil {
		r.Thresholds.Heavy = *v
	}
	if r.Thresholds.Heavy <= r.Thresholds.Standard {
		return fmt.Errorf("models.yaml: pinball.thresholds.heavy (%d) must be greater than standard (%d)", r.Thresholds.Heavy, r.Thresholds.Standard)
	}
	eff := func(k string) int {
		if v, ok := p.Scoring[k]; ok {
			return v
		}
		return scoringDefaults[k]
	}
	for _, k := range []string{"long_chars", "very_long_chars"} {
		if eff(k) <= 0 {
			return fmt.Errorf("models.yaml: pinball.scoring.%s must be greater than 0", k)
		}
	}
	if eff("very_long_chars") <= eff("long_chars") {
		return fmt.Errorf("models.yaml: pinball.scoring.very_long_chars must be greater than long_chars")
	}
	for _, k := range []string{"large_context_tokens", "very_large_context_tokens"} {
		if v, ok := p.Scoring[k]; ok && v <= 0 {
			return fmt.Errorf("models.yaml: pinball.scoring.%s must be greater than 0 (leave it out to turn the signal off)", k)
		}
	}
	small, hasSmall := p.Scoring["large_context_tokens"]
	if big, ok := p.Scoring["very_large_context_tokens"]; ok && (!hasSmall || big <= small) {
		return fmt.Errorf("models.yaml: pinball.scoring.very_large_context_tokens needs a smaller large_context_tokens")
	}
	for _, k := range []string{"max_heavy_keywords", "short_chars", "small_output_tokens", "heavy_min_output_tokens"} {
		if eff(k) < 0 {
			return fmt.Errorf("models.yaml: pinball.scoring.%s must not be negative", k)
		}
	}
	if st := p.Sticky; st != nil {
		if st.Sessions <= 0 {
			return fmt.Errorf("models.yaml: pinball.sticky.sessions must be greater than 0")
		}
		if st.TTLSeconds == 0 {
			st.TTLSeconds = 3600 // pinball's default
		}
		if st.TTLSeconds < 0 {
			return fmt.Errorf("models.yaml: pinball.sticky.ttl_seconds must be greater than 0")
		}
	}
	for i, w := range p.WrappedUserMessages {
		if w.Prefix == "" {
			return fmt.Errorf("models.yaml: pinball.wrapped_user_messages[%d].prefix must not be empty", i)
		}
	}
	extra, err := r.resolveExtraModels(p.Models)
	if err != nil {
		return err
	}
	primarySet := map[Tier]string{}
	for i, m := range extra {
		r.Models = append(r.Models, m)
		if p.Models[i].Primary {
			if prev, dup := primarySet[m.Tier]; dup {
				return fmt.Errorf("models.yaml: pinball.models.%s: tier %s already has primary model %s", m.PinballName, m.Tier, prev)
			}
			primarySet[m.Tier] = m.PinballName
			r.Tiers[m.Tier] = append([]string{m.PinballName}, r.Tiers[m.Tier]...)
			if m.Tier == TierStandard {
				r.Fallback = m.PinballName
			}
		} else {
			r.Tiers[m.Tier] = append(r.Tiers[m.Tier], m.PinballName)
		}
	}
	r.Sticky, r.Wrapped = p.Sticky, p.WrappedUserMessages
	r.Scoring = p.Scoring
	r.HeavyKeywords, r.LightKeywords = p.HeavyKeywords, p.LightKeywords
	r.NormalizeReasoningEffort = p.NormalizeReasoningEffort
	return nil
}

func (r *Resolved) resolveExtraModels(entries []PoolEntry) ([]Model, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	existing := map[string]bool{}
	for _, m := range r.Models {
		existing[m.PinballName] = true
	}
	out := make([]Model, 0, len(entries))
	for _, e := range entries {
		if !modelName.MatchString(e.Name) {
			return nil, fmt.Errorf("models.yaml: pinball.models.%s: name may only contain letters, digits and . _ : / -", e.Name)
		}
		if reserved[e.Name] || strings.HasPrefix(e.Name, "pinball-") {
			return nil, fmt.Errorf("models.yaml: pinball.models.%s: collides with a pinball model name", e.Name)
		}
		if strings.HasPrefix(e.Name, failoverPrefix) {
			return nil, fmt.Errorf("models.yaml: pinball.models.%s: uses the reserved %s prefix", e.Name, failoverPrefix)
		}
		if existing[e.Name] {
			return nil, fmt.Errorf("models.yaml: pinball.models.%s: already in the default pool", e.Name)
		}
		switch e.Tier {
		case TierLight, TierStandard, TierHeavy:
		default:
			return nil, fmt.Errorf("models.yaml: pinball.models.%s: unknown tier %q (want light, standard or heavy)", e.Name, e.Tier)
		}
		fam := e.Provider
		if fam == "" {
			switch r.Provider {
			case config.ProviderCopilot:
				fam = UpstreamCopilot
			case config.ProviderOllama:
				fam = UpstreamOllama
			default:
				fam = UpstreamAnthropic
			}
		}
		switch fam {
		case UpstreamCopilot, UpstreamOpenAI, UpstreamAnthropic, UpstreamOllama, UpstreamOpenRouter:
		default:
			return nil, fmt.Errorf("models.yaml: pinball.models.%s: unknown provider %q (want copilot, openai, anthropic, ollama or openrouter)", e.Name, fam)
		}
		up := e.Model
		if up == "" {
			up = e.Name
		}
		tokens := e.PromptTokens
		if tokens == 0 {
			switch {
			case fam == UpstreamOllama:
				tokens = ollamaPromptTokens
			case e.Tier == TierLight:
				tokens = 100000
			default:
				tokens = 200000
			}
		}
		out = append(out, Model{PinballName: e.Name, Tier: e.Tier, UpstreamProvider: fam, UpstreamModel: up, PromptTokens: tokens})
	}
	return out, nil
}

// ScoringLines renders the scoring overrides as sorted "key: value" lines
// (empty when none), for the templates to indent.
func (r *Resolved) ScoringLines() []string {
	keys := make([]string, 0, len(r.Scoring))
	for k := range r.Scoring {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, fmt.Sprintf("%s: %d", k, r.Scoring[k]))
	}
	return out
}

// Keyword lists from pinball 0.8.0's packaged pinball.yaml. A mounted config
// replaces the packaged one whole, so they are rendered to keep keyword scoring.
var (
	heavyKeywords = []string{
		"architecture", "architect", "refactor", "debug", "root cause", "race condition",
		"deadlock", "concurrency", "prove", "proof", "security", "vulnerability", "migrate",
		"migration", "optimize", "performance", "algorithm", "trade-off", "tradeoff",
		"distributed", "invariant", "investigate",
	}
	lightKeywords = []string{
		"title", "summarize", "summary", "translate", "classify", "extract", "rephrase",
		"one word", "yes or no", "tl;dr",
	}
)

// HeavyKeywordLines renders pinball's heavy_keywords as quoted YAML list items for
// the templates to indent: the models.yaml list when set, else pinball's defaults.
func (r *Resolved) HeavyKeywordLines() []string {
	return keywordLines(r.HeavyKeywords, heavyKeywords)
}

// LightKeywordLines is HeavyKeywordLines for light_keywords.
func (r *Resolved) LightKeywordLines() []string {
	return keywordLines(r.LightKeywords, lightKeywords)
}

func keywordLines(set *[]string, defaults []string) []string {
	words := defaults
	if set != nil {
		words = *set
	}
	out := make([]string, 0, len(words))
	for _, w := range words {
		out = append(out, "- "+strconv.Quote(w))
	}
	return out
}

// WrappedLines renders wrapped_user_messages as JSON flow mappings (valid YAML, so
// quoting and escaping need no extra code) for the templates to indent.
func (r *Resolved) WrappedLines() []string {
	out := make([]string, 0, len(r.Wrapped))
	for _, w := range r.Wrapped {
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false) // "<skill>" prefixes stay readable
		_ = enc.Encode(w)        // encoding plain strings cannot fail
		out = append(out, "- "+strings.TrimSpace(b.String()))
	}
	return out
}
