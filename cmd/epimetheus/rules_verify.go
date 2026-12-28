package main

import (
	"bufio"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/rules"
	"github.com/tony140600/epimetheus/internal/verify"
)

func cmdRulesVerify(args []string) error {
	var c common
	f := newFS("rules verify", &c)
	path := f.String("rules", "", "your rules (the same as given to the proxy)")
	upstream := f.String("upstream", "", "test service as name=url, e.g. github=https://api.github.com")
	tokenEnv := f.String("token-env", "", "environment variable with the token of the TEST account")
	create := f.String("create", "", "collection path that creates the test data")
	createBody := f.String("create-body", "", "JSON body that creates the test data")
	action := f.String("action", "", "path of the call to try, ending in {{created.FIELD}}")
	body := f.String("body", "", "JSON body of the call to try")
	var ignore multi
	f.Var(&ignore, "ignore", "field allowed to differ (repeatable)")
	pos, _, err := parse(f, args)
	if err != nil {
		return err
	}
	name, base, ok := strings.Cut(*upstream, "=")
	if len(pos) != 1 || !ok || *action == "" || *tokenEnv == "" {
		return errors.New("usage: epimetheus rules verify <rule> --rules DIR --upstream name=url --token-env VAR --action PATH [--body JSON] [--create PATH --create-body JSON]")
	}
	token := os.Getenv(*tokenEnv)
	if token == "" {
		return fmt.Errorf("%s is empty", *tokenEnv)
	}
	rs, err := rules.Load(*path)
	if err != nil {
		return err
	}
	var rule *rules.Rule
	for _, r := range rs.Rules {
		if r.Switchable() && r.Key() == pos[0] {
			rule = r
		}
	}
	if rule == nil || rule.Provider != name {
		return fmt.Errorf("no rule %q for the service %q", pos[0], name)
	}
	keyPath := envOr("EPIMETHEUS_APPROVER_KEY", proxy.DefaultApproverKeyPath())
	pub := envOr("EPIMETHEUS_APPROVER_PUBKEY", proxy.ApproverPublicKeyFromFile(keyPath))
	sw, err := switches(rs, c.dataDir, pub)
	if err != nil {
		return err
	}
	fmt.Printf("This really writes to %s with the token in %s. Use a test account only.\n  create: %s\n  try:    %s %s\nContinue? [y/N] ", base, *tokenEnv, *create, rule.Method, *action)
	a, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if !strings.EqualFold(strings.TrimSpace(a), "y") {
		return errors.New("nothing done")
	}
	pass, err := readSecret("Approver key passphrase (to sign the result): ")
	if err != nil {
		return err
	}
	signer, err := proxy.LoadApproverKey(keyPath, pass)
	if err != nil {
		return err
	}
	if base64.StdEncoding.EncodeToString(signer.Public().(ed25519.PublicKey)) != pub {
		return errors.New("this approver key does not match the public key the proxy trusts")
	}
	ctx, cancel := sigCtx()
	defer cancel()
	h := http.Header{"Authorization": {"Bearer " + token}}
	if name == "supabase" {
		h.Set("apikey", token)
	}
	err = verify.Run(ctx, verify.Test{Rule: rule, Service: name, BaseURL: base, Header: h, Create: *create, CreateIn: *createBody,
		Action: *action, Body: *body, Ignore: ignore}, logf)
	if err != nil {
		return fmt.Errorf("NOT verified: %w", err)
	}
	if err := sw.MarkProven(rule, signer); err != nil {
		return err
	}
	fmt.Printf("VERIFIED: %s (%s). If it was off it stays off.\n", rule.Key(), sw.Status(rule))
	return nil
}
