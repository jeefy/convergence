package models

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// ParseImages extracts the `images:` list of models.yaml (image generation models served
// through agentgateway's native Copilot provider). Nil when absent.
func ParseImages(data []byte) ([]string, error) {
	var f struct {
		Images []string `yaml:"images"`
	}
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parsing models.yaml: %w", err)
	}
	for _, n := range f.Images {
		if !modelName.MatchString(n) || reserved[n] || strings.HasPrefix(n, "pinball-") || strings.HasPrefix(n, failoverPrefix) {
			return nil, fmt.Errorf("models.yaml: images: invalid model name %q", n)
		}
	}
	return f.Images, nil
}
