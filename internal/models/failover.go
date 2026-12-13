package models

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Failover is the `failover:` block of models.yaml: per model name, the steps
// agentgateway falls through to, in order, when the model's provider fails.
type Failover map[string][]Step

// Step is one failover step: an upstream checked like a passthrough entry
// (never auth: oauth) plus an optional prompt size limit.
type Step struct {
	Passthrough
	// PromptTokens skips the step when the request's estimated prompt size
	// (3.5 characters per token over the whole body) is larger. 0 = no limit.
	PromptTokens int
}

type stepEntry struct {
	Provider     string `yaml:"provider"`
	Model        string `yaml:"model"`
	BaseURL      string `yaml:"base_url"`
	KeyEnv       string `yaml:"api_key_env"`
	PromptTokens *int   `yaml:"prompt_tokens"`
	Auth         string `yaml:"auth"`
}

const (
	maxFailoverSteps = 3
	// failoverPrefix starts every generated internal model name, so user model
	// names (passthrough, pinball.models, images) may not use it.
	failoverPrefix = "failover/"
)

// ParseFailover extracts the `failover:` block (strict). Nil when absent.
// Keys are checked against the resolved models by ApplyFailover.
func ParseFailover(data []byte) (Failover, error) {
	var f struct {
		Failover yaml.Node `yaml:"failover"`
	}
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parsing models.yaml: %w", err)
	}
	if f.Failover.IsZero() || f.Failover.ShortTag() == "!!null" {
		return nil, nil // absent, or every chain commented out
	}
	var m map[string][]stepEntry
	b, _ := yaml.Marshal(&f.Failover)
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		if strings.Contains(err.Error(), "unknown anchor") {
			return nil, fmt.Errorf("models.yaml: failover: %w (anchors used inside failover: must be defined inside it)", err)
		}
		return nil, fmt.Errorf("models.yaml: failover: %w", err)
	}
	out := Failover{}
	for key, entries := range m {
		if len(entries) == 0 || len(entries) > maxFailoverSteps {
			return nil, fmt.Errorf("models.yaml: failover.%s: needs 1 to %d steps, got %d", key, maxFailoverSteps, len(entries))
		}
		steps := make([]Step, 0, len(entries))
		for i, e := range entries {
			where := fmt.Sprintf("failover.%s[%d]", key, i)
			if e.Auth != "" {
				return nil, fmt.Errorf("models.yaml: %s: auth is not supported on failover steps (subscription tokens never serve fall-through traffic)", where)
			}
			p, err := checkEntry(where, passthroughEntry{Provider: e.Provider, Model: e.Model, BaseURL: e.BaseURL, KeyEnv: e.KeyEnv})
			if err != nil {
				return nil, err
			}
			s := Step{Passthrough: p}
			if e.PromptTokens != nil {
				if *e.PromptTokens <= 0 {
					return nil, fmt.Errorf("models.yaml: %s: prompt_tokens must be greater than 0", where)
				}
				s.PromptTokens = *e.PromptTokens
			}
			steps = append(steps, s)
		}
		out[key] = steps
	}
	return out, nil
}
