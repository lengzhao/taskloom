package workspace

import (
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/security"
	"gopkg.in/yaml.v3"
	"io"
	"strings"
)

// Decode only the portable flat document. Explicitly reject YAML merge,
// alias and duplicate keys rather than interpreting a deployment config.
func parseProfile(raw string) (security.AgentProfile, error) {
	var p security.AgentProfile
	invalid := fault.Input(fault.CodeInvalid, "YAML")
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var doc yaml.Node
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode || dec.Decode(new(yaml.Node)) != io.EOF {
		return p, invalid
	}
	fields := map[string]*string{"name": &p.Name, "runtime": &p.Runtime, "model": &p.Model, "effort": &p.Effort, "description": &p.Description, "instructions": &p.Prompt}
	items := doc.Content[0].Content
	for i := 0; i < len(items); i += 2 {
		k, v := items[i], items[i+1]
		dest := fields[k.Value]
		if dest == nil || k.Kind != yaml.ScalarNode || v.Kind != yaml.ScalarNode || v.ShortTag() != "!!str" {
			return security.AgentProfile{}, invalid
		}
		*dest = v.Value
		delete(fields, k.Value)
	}
	if strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.Runtime) == "" {
		return security.AgentProfile{}, invalid
	}
	return p, nil
}
