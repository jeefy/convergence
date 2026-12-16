package k8s

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"text/template"

	"github.com/jeefy/convergence/internal/models"
	"github.com/jeefy/convergence/internal/templates"
)

// entry is one pinball model as rendered into pinball.yaml and agentgateway.
type entry struct {
	Name         string
	Ref          string // agentgateway provider name serving it
	Upstream     string
	PromptTokens int
	OAuth        bool // subscription token: Anthropic needs its Claude Code system block first, so no system prompt is prepended
	Transform    models.Transform
}

type templateData struct {
	Passthrough []entry
	// Steps are the concrete models of the failover chains (Resolved.FailoverModels).
	Steps []entry
	*ClusterOptions
	R             *models.Resolved
	Entries       []entry
	Fallback      string
	UseOpenAI     bool
	UseAnthropic  bool
	UseOpenRouter bool
	Images        templates.Images
	Endpoints     []models.Passthrough
	KeyEnvs       []string
	// StandinPatterns is the patterns file indented for a ConfigMap block scalar ("" = unset).
	StandinPatterns string
	// tmpl is the parsed manifests template; ConfigSum renders its blocks.
	tmpl *template.Template
}

// ConfigSum returns the sha256 of the named template block as rendered with d.
// The blocks wrap the data of ConfigMaps that their workload reads only at
// startup. The sum goes into a pod-template annotation, so `cluster install`
// rolls a Deployment exactly when that config changed. Never hash Secret
// material this way: annotations are not secret.
func (d *templateData) ConfigSum(block string) (string, error) {
	var buf bytes.Buffer
	if err := d.tmpl.ExecuteTemplate(&buf, block, d); err != nil {
		return "", fmt.Errorf("rendering %s for its checksum: %w", block, err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(buf.Bytes())), nil
}

func newTemplateData(opts *ClusterOptions, res *models.Resolved) *templateData {
	imgs := templates.PinnedImages
	if opts.ImageAgentGateway != "" {
		imgs.AgentGateway = opts.ImageAgentGateway
	}
	if opts.ImageStandIn != "" {
		imgs.StandIn = opts.ImageStandIn
	}
	if opts.ImagePinball != "" {
		imgs.Pinball = opts.ImagePinball
	}
	if opts.ImageCopilotAPI != "" {
		imgs.CopilotAPI = opts.ImageCopilotAPI
	}

	d := &templateData{
		ClusterOptions: opts,
		R:              res,
		Fallback:       res.Fallback,
		UseOpenAI:      res.UsesFamily(models.UpstreamOpenAI),
		UseAnthropic:   res.UsesFamily(models.UpstreamAnthropic),
		UseOpenRouter:  res.UsesFamily(models.UpstreamOpenRouter),
		Images:         imgs,
		Endpoints:      res.Endpoints(),
		KeyEnvs:        res.KeyEnvs(),
	}
	for _, m := range res.Models {
		d.Entries = append(d.Entries, entry{Name: m.PinballName, Ref: refFor(m.UpstreamProvider), Upstream: m.UpstreamModel, PromptTokens: m.PromptTokens, Transform: res.ModelTransform(m)})
	}
	for _, p := range res.Passthrough {
		d.Passthrough = append(d.Passthrough, entry{Name: p.Name, Ref: p.Ref(refFor(p.Provider)), Upstream: p.Model, OAuth: p.Auth == models.AuthOAuth, Transform: res.PassthroughTransform(p)})
	}
	for _, s := range res.FailoverModels() {
		d.Steps = append(d.Steps, entry{Name: s.Name, Ref: s.Ref(refFor(s.Provider)), Upstream: s.Model, Transform: s.Transform})
	}
	return d
}

func refFor(family string) string {
	switch family {
	case models.UpstreamOpenAI:
		return "openai-direct"
	case models.UpstreamAnthropic:
		return "anthropic-direct"
	case models.UpstreamOpenRouter:
		return "openrouter-direct"
	}
	return "copilot-completions"
}
