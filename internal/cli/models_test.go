package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeefy/convergence/internal/models"
)

func TestModelsInit_doesNotClobber(t *testing.T) {
	e := newFakeEnv(t)
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.dir, models.FileName)
	if err := os.WriteFile(path, []byte("mine: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	t.Cleanup(func() { rootCmd.SetOut(nil) })

	if err := runCLI(t, "models", "init"); err != nil {
		t.Fatal(err)
	}

	b, err := os.ReadFile(path)
	if err != nil || string(b) != "mine: true\n" {
		t.Fatalf("clobbered: %q %v", b, err)
	}
	mustContain(t, out.String(), "already exists")
}

func TestModelsInit_createsStarter(t *testing.T) {
	e := newFakeEnv(t)
	if err := runCLI(t, "models", "init"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(e.dir, models.FileName))
	if err != nil || string(b) != models.StarterFile() {
		t.Fatalf("starter not written: %v", err)
	}
}

func TestModels_listsTiersForProvider(t *testing.T) {
	e := newFakeEnv(t)
	e.saveCfg(t, nil)
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	t.Cleanup(func() { rootCmd.SetOut(nil) })
	if err := runCLI(t, "models"); err != nil {
		t.Fatal(err)
	}
	mustContain(t, out.String(), "Provider: direct", "TIER", "UPSTREAM")
	if strings.Contains(out.String(), "FAILOVER") {
		t.Errorf("FAILOVER section without a failover: block:\n%s", out.String())
	}
}

func TestModels_listsFailoverChains(t *testing.T) {
	e := newFakeEnv(t)
	e.saveCfg(t, nil) // provider direct: claude-haiku-5.5 is anthropic/claude-haiku-5-5
	// claude-haiku-5.5 is both a Pinball model and a passthrough, so it chains
	// both routes, each from its own primary. kimi-k3 is not the first model
	// of its tier and aaa-unchained is the first passthrough, so a primary
	// looked up by position or tier shows up as the wrong model.
	yml := `pinball:
  models:
    kimi-k3: {tier: standard, provider: openrouter, model: moonshotai/kimi-k3}
passthrough:
  aaa-unchained: {provider: openai, model: gpt-5.5}
  claude-haiku-5.5: {provider: openai, model: gpt-5.5-mini, base_url: 'https://llm.example/v1', api_key_env: FAKE_PASS_KEY}
failover:
  kimi-k3:
    - {provider: openai, model: gpt-5.5, api_key_env: FAKE_STEP_KEY}
  claude-haiku-5.5:
    - {provider: ollama, model: qwen4-35b-a3b, base_url: 'http://llm-host:8081', prompt_tokens: 48000}
    - {provider: openrouter, model: anthropic/claude-haiku-5.5, base_url: 'https://or.example/api/v1'}
`
	if err := os.WriteFile(filepath.Join(e.dir, models.FileName), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	t.Cleanup(func() { rootCmd.SetOut(nil) })
	if err := runCLI(t, "models"); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	mustContain(t, got, "TIER")
	// The section ends the output, one line per chain in res.Failover order.
	want := "\n\nFAILOVER\n" +
		"pinball-claude-haiku-5.5: anthropic/claude-haiku-5-5 -> ollama/qwen4-35b-a3b (prompt_tokens 48000) -> openrouter/anthropic/claude-haiku-5.5\n" +
		"claude-haiku-5.5: openai/gpt-5.5-mini -> ollama/qwen4-35b-a3b (prompt_tokens 48000) -> openrouter/anthropic/claude-haiku-5.5\n" +
		"pinball-kimi-k3: openrouter/moonshotai/kimi-k3 -> openai/gpt-5.5\n"
	if !strings.HasSuffix(got, want) {
		t.Errorf("output does not end with\n%s\ngot:\n%s", want, got)
	}
	// Only provider and model names: no base URLs and no key env names.
	for _, s := range []string{"example", "8081", "FAKE_", "OPENROUTER_API_KEY"} {
		if strings.Contains(got, s) {
			t.Errorf("output shows %q:\n%s", s, got)
		}
	}
}

func TestModels_when_badOverrideFile(t *testing.T) {
	e := newFakeEnv(t)
	e.saveCfg(t, nil)
	if err := os.WriteFile(filepath.Join(e.dir, models.FileName), []byte("direct: [unclosed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runCLI(t, "models"); err == nil {
		t.Fatal("want error for corrupt models.yaml")
	}
}

func TestModels_when_corruptConfig(t *testing.T) {
	e := newFakeEnv(t)
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, "config.yaml"), []byte("::: bad\n\t-"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runCLI(t, "models"); err == nil {
		t.Fatal("want error")
	}
}

// failingWriter fails each write that contains its text ("" fails them all),
// like a stdout that closes partway through.
type failingWriter string

func (w failingWriter) Write(p []byte) (int, error) {
	if !strings.Contains(string(p), string(w)) {
		return len(p), nil
	}
	return 0, errors.New("write failed")
}

func TestModels_when_writeFails(t *testing.T) {
	for _, tc := range []struct{ name, failOn, yml string }{
		{"tier table", "", ""},
		{"failover section", "FAILOVER", "failover:\n  claude-haiku-5.5:\n    - {provider: openai, model: gpt-5.5-mini}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFakeEnv(t)
			e.saveCfg(t, nil)
			if tc.yml != "" {
				if err := os.WriteFile(filepath.Join(e.dir, models.FileName), []byte(tc.yml), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			rootCmd.SetOut(failingWriter(tc.failOn))
			t.Cleanup(func() { rootCmd.SetOut(nil) })
			if err := runCLI(t, "models"); err == nil || !strings.Contains(err.Error(), "write failed") {
				t.Fatalf("got %v, want the write error", err)
			}
		})
	}
}

func TestPrintFailover_when_primaryMissing(t *testing.T) {
	for _, c := range []models.Chain{
		{Public: "pinball-gone", Key: "gone", Pinball: true},
		{Public: "gone", Key: "gone"},
	} {
		var out bytes.Buffer
		err := printFailover(&out, &models.Resolved{Failover: []models.Chain{c}})
		if err == nil || !strings.Contains(err.Error(), "failover chain "+c.Public+":") || !strings.HasSuffix(err.Error(), " (a bug)") {
			t.Errorf("%s: got %v, want an error naming the chain, ending in (a bug)", c.Public, err)
		}
		if out.Len() != 0 {
			t.Errorf("%s: wrote %q before failing", c.Public, out.String())
		}
	}
}
