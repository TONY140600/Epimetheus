package main

import (
	"bytes"
	"os"

	"github.com/tony140600/epimetheus/internal/rules"
	"github.com/tony140600/epimetheus/internal/ui"
)

// drafter backs the "Generate rules" button: drafts go into dir, switched off.
func drafter(dir string) func(ui.DraftRequest) (string, *rules.RuleSet, error) {
	return func(in ui.DraftRequest) (string, *rules.RuleSet, error) {
		// "=" keeps a value from being read as another flag.
		args := []string{"--name=" + in.Name, "--openapi=" + in.Spec, "--out=" + dir}
		for _, p := range in.Paths {
			args = append(args, "--path="+p)
		}
		if in.Dry {
			args = append(args, "--dry-run")
		}
		key := in.Key
		if key == "" {
			key = os.Getenv("GEMINI_API_KEY")
		}
		var out bytes.Buffer
		if err := draftRules(args, key, &out); err != nil {
			return "", nil, err
		}
		set, err := rules.Load(dir)
		if err == nil {
			err = set.CheckKeys()
		}
		return out.String(), set, err
	}
}
