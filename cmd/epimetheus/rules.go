package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"text/tabwriter"

	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/rules"
)

// switches opens the rule switches. pub may be empty: then no rule can be switched on.
func switches(rs *rules.RuleSet, dataDir, pub string) (*rules.Switches, error) {
	if err := rs.CheckKeys(); err != nil {
		return nil, err
	}
	var key ed25519.PublicKey
	if pub != "" {
		raw, err := base64.StdEncoding.DecodeString(pub)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			return nil, errors.New("invalid approver public key")
		}
		key = raw
	}
	return rules.NewSwitches(dataDir, key), nil
}

func warnOff(rs *rules.RuleSet, sw *rules.Switches) {
	for _, r := range rs.Rules {
		if sw.Status(r) == rules.StatusOff {
			logf("rule %s is OFF: matching writes wait for approval (see `epimetheus rules list`)", r.Key())
		}
	}
}

func rulesFlag(path string) string {
	if path == "" {
		return ""
	}
	abs, _ := filepath.Abs(path)
	return " --rules " + abs
}

// effect says in plain words what a rule does while it is on.
func effect(r *rules.Rule) string {
	switch {
	case r.EffectClass == "READ_ONLY":
		return "treated as a read: passes without approval"
	case r.Compensate == nil || r.Compensate.Strategy == "none":
		return "no undo stored"
	}
	undo := r.Compensate.Method + " " + r.Compensate.URLTemplate
	if r.Compensate.Tool != "" {
		undo = "tool " + r.Compensate.Tool
	}
	if r.RequireApproval {
		return "always asks; undo with " + undo
	}
	return "undo with " + undo
}

func cmdRules(args []string) error {
	if len(args) > 0 && args[0] == "draft" {
		return cmdDraft(args[1:])
	}
	if len(args) > 0 && args[0] == "verify" {
		return cmdRulesVerify(args[1:])
	}
	var c common
	fs := newFS("rules", &c)
	path := fs.String("rules", "", "your rules (the same as given to the proxy)")
	keyPath := fs.String("approver-key", os.Getenv("EPIMETHEUS_APPROVER_KEY"), "encrypted approver private key file")
	pub := fs.String("approver-pubkey", os.Getenv("EPIMETHEUS_APPROVER_PUBKEY"), "public key the proxy trusts")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return errors.New("usage: epimetheus rules list | enable <id> | disable <id> [--rules DIR]")
	}
	if *keyPath == "" {
		*keyPath = proxy.DefaultApproverKeyPath()
	}
	if *pub == "" {
		*pub = proxy.ApproverPublicKeyFromFile(*keyPath)
	}
	rs, err := rules.Load(*path)
	if err != nil {
		return err
	}
	sw, err := switches(rs, c.dataDir, *pub)
	if err != nil {
		return err
	}
	if pos[0] == "list" {
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "RULE\tSTATE\tCALL\tWHEN ON")
		for _, r := range rs.Rules {
			if !r.Switchable() {
				continue
			}
			call := r.Method + " " + r.PathPattern
			if r.Tool != "" {
				call = "tool " + r.Tool
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Key(), sw.Status(r), call, effect(r))
		}
		return tw.Flush()
	}
	if (pos[0] != "enable" && pos[0] != "disable") || len(pos) != 2 {
		return errors.New("usage: epimetheus rules list | enable <id> | disable <id> [--rules DIR]")
	}
	var rule *rules.Rule
	for _, r := range rs.Rules {
		if r.Switchable() && r.Key() == pos[1] {
			rule = r
		}
	}
	if rule == nil {
		return fmt.Errorf("no switchable rule %q: see `epimetheus rules list` (your own rules need --rules)", pos[1])
	}
	if pos[0] == "disable" {
		if err := sw.Set(rule, false, nil); err != nil {
			return err
		}
		fmt.Printf("%s is off (data dir %s)\n", rule.Key(), c.dataDir)
		return nil
	}
	fmt.Fprintf(os.Stderr, "Switching on %s\n  call:    %s %s%s\n  when on: %s\n", rule.Key(), rule.Method, rule.PathPattern, rule.Tool, effect(rule))
	if !rule.Builtin && rule.EffectClass != "READ_ONLY" && !sw.Proven(rule) {
		fmt.Fprintln(os.Stderr, "  not verified: matching writes will still ask for approval, and the undo is stored")
	}
	pass, err := readSecret("Approver key passphrase: ")
	if err != nil {
		return err
	}
	signer, err := proxy.LoadApproverKey(*keyPath, pass)
	if err != nil {
		return err
	}
	if base64.StdEncoding.EncodeToString(signer.Public().(ed25519.PublicKey)) != *pub {
		return errors.New("this approver key does not match the public key the proxy trusts")
	}
	if err := sw.Set(rule, true, signer); err != nil {
		return err
	}
	fmt.Printf("%s: %s (data dir %s)\n", rule.Key(), sw.Status(rule), c.dataDir)
	return nil
}
