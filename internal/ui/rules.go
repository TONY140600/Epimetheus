package ui

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/rules"
)

// Rules is what the inspector needs for its Rules page.
type Rules struct {
	Set      *rules.RuleSet
	Switches *rules.Switches
	KeyPath  string // approver key file; "" = this inspector can only switch off
	Pub      string // base64 public key the proxy trusts
	WhyNot   string // shown when rules cannot be switched on here

	// Draft asks the model for new rules and returns its report and the reloaded rules.
	// nil: this inspector cannot draft.
	Draft func(DraftRequest) (string, *rules.RuleSet, error)

	mu       sync.RWMutex // guards Set
	drafting sync.Mutex
}

// DraftRequest is what the "Generate rules" form sends. Key is used once and never stored.
type DraftRequest struct {
	Name  string   `json:"name"`
	Spec  string   `json:"spec"`
	Paths []string `json:"paths"`
	Key   string   `json:"key"`
	Dry   bool     `json:"dry_run"`
}

func (p *Rules) list() []*rules.Rule {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.Set.Rules
}

type ruleView struct {
	Key     string `json:"key"`
	Hash    string `json:"hash"`
	Service string `json:"service"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Checked string `json:"checked"`
	Effect  string `json:"when_on"`
	Undo    string `json:"undo"`
	Call    string `json:"call"`
	Inverse string `json:"inverse"`
}

// Plain titles of the built-in rules.
var titles = map[string]string{
	"github_add_label": "Add a label to an issue", "github_create_issue": "Create an issue",
	"github_create_comment": "Comment on an issue", "github_create_pr": "Open a pull request",
	"github_create_ref": "Create a branch or tag", "postgrest_insert": "Add rows",
	"postgrest_update": "Change rows", "postgrest_delete": "Delete rows",
}

// describe is written by code from what the rule does, never taken from the rule's own note.
func describe(r *rules.Rule) ruleView {
	v := ruleView{Key: r.Key(), Hash: r.Hash(), Service: r.Provider, Title: titles[r.ID], Call: r.Method + " " + r.PathPattern}
	if r.Tool != "" {
		v.Service, v.Call = "MCP tools", "tool "+r.Tool
	}
	if v.Service == "" {
		v.Service = "Any service"
	}
	if !r.Builtin || v.Title == "" {
		v.Title = r.ID
	}
	c := r.Compensate
	switch {
	case r.EffectClass == "READ_ONLY":
		v.Undo = "Nothing: the rule says this call only reads."
	case c == nil || c.Strategy == "none":
		v.Undo = "No undo is stored."
	case c.Tool != "":
		v.Inverse, v.Undo = "tool "+c.Tool+" "+c.ArgsTemplate, "By calling the tool "+c.Tool+"."
	default:
		v.Inverse = strings.TrimSpace(c.Method + " " + c.URLTemplate + " " + c.BodyTemplate)
		switch {
		case r.Before != "" && c.Method == "POST":
			v.Undo = "The deleted data, read before the call, is inserted again. This can fail."
		case r.Before != "":
			v.Undo = "The previous values, read before the call, are written back."
		case strings.Contains(c.BodyTemplate, `"state":"closed"`):
			v.Undo = "What the call created is closed (not deleted)."
		case c.Method == "DELETE":
			v.Undo = "What the call created is deleted."
		default:
			v.Undo = "By sending a " + c.Method + " request (below)."
		}
	}
	verified := r.Builtin
	switch {
	case r.RequireApproval:
		v.Effect = "These calls still ask for your approval. The undo is stored."
	case r.EffectClass == "READ_ONLY":
		v.Effect = "These calls pass without asking you."
	case !verified:
		v.Effect = "These calls still ask for your approval, because the undo is not verified. The undo is stored."
	case c == nil || c.Strategy == "none":
		v.Effect = "These calls pass without asking you."
	default:
		v.Effect = "These calls pass without asking you, and can be undone."
	}
	return v
}

// Wrong passphrases are slowed down: after three, each one doubles the wait.
type limiter struct {
	mu    sync.Mutex // also lets only one passphrase be tried at a time
	fails int
	until time.Time
}

const freeTries, maxWait = 3, 5 * time.Minute

func (l *limiter) failed(now time.Time) {
	l.fails++
	if n := l.fails - freeTries; n >= 0 {
		l.until = now.Add(min(5*time.Second<<min(n, 10), maxWait))
	}
}

func registerRules(mux *http.ServeMux, p *Rules, token string, j func(http.ResponseWriter, int, any)) {
	lim := &limiter{}
	fail := func(w http.ResponseWriter, code int, msg string) { j(w, code, map[string]string{"error": msg}) }
	canEnable := p != nil && p.KeyPath != "" && p.Pub != "" && token != ""
	find := func(key string) *rules.Rule {
		if p == nil {
			return nil
		}
		for _, r := range p.list() {
			if r.Switchable() && r.Key() == key {
				return r
			}
		}
		return nil
	}
	mux.HandleFunc("GET /api/rules", func(w http.ResponseWriter, r *http.Request) {
		out := []ruleView{}
		why := ""
		if p != nil {
			why = p.WhyNot
			for _, rule := range p.list() {
				if !rule.Switchable() {
					continue
				}
				v := describe(rule)
				v.State = p.Switches.Status(rule)
				v.Checked = "not verified"
				if rule.Builtin {
					v.Checked = "built-in"
				} else if p.Switches.Proven(rule) && rule.EffectClass != "READ_ONLY" {
					v.Checked = "verified"
					if !rule.RequireApproval {
						v.Effect = "These calls pass without asking you, and can be undone."
					}
				}
				out = append(out, v)
			}
		}
		j(w, 200, map[string]any{"can_draft": p != nil && p.Draft != nil && token != "", "can_enable": canEnable, "why_not": why, "rules": out})
	})
	mux.HandleFunc("POST /api/draft", func(w http.ResponseWriter, r *http.Request) {
		if p == nil || p.Draft == nil || token == "" {
			fail(w, 403, "this inspector cannot generate rules")
			return
		}
		var in DraftRequest
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in) != nil {
			fail(w, 400, "invalid request")
			return
		}
		if !strings.HasPrefix(in.Spec, "https://") {
			fail(w, 400, "the specification must be an https:// address")
			return
		}
		if !p.drafting.TryLock() {
			fail(w, 409, "a generation is already running")
			return
		}
		defer p.drafting.Unlock()
		report, set, err := p.Draft(in)
		if err != nil {
			fail(w, 422, err.Error())
			return
		}
		if set != nil {
			p.mu.Lock()
			p.Set = set
			p.mu.Unlock()
		}
		j(w, 200, map[string]string{"report": report})
	})
	mux.HandleFunc("POST /api/rules/{verb}", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Key, Hash, Passphrase string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
			fail(w, 400, "invalid request")
			return
		}
		rule := find(in.Key)
		if rule == nil {
			fail(w, 404, "no such rule")
			return
		}
		switch r.PathValue("verb") {
		case "disable":
			if err := p.Switches.Set(rule, false, nil); err != nil {
				fail(w, 500, err.Error())
				return
			}
		case "enable":
			if !canEnable {
				fail(w, 403, "rules cannot be switched on from this inspector")
				return
			}
			if in.Hash != rule.Hash() { // sign only what was shown
				fail(w, 409, "the rule changed since the page was loaded: reload it")
				return
			}
			lim.mu.Lock()
			defer lim.mu.Unlock()
			if wait := time.Until(lim.until); wait > 0 {
				fail(w, 429, fmt.Sprintf("too many wrong passphrases: try again in %d seconds", int(wait.Seconds())+1))
				return
			}
			signer, err := proxy.LoadApproverKey(p.KeyPath, in.Passphrase)
			if err != nil {
				lim.failed(time.Now())
				fail(w, 403, err.Error())
				return
			}
			defer clear(signer)
			if base64.StdEncoding.EncodeToString(signer.Public().(ed25519.PublicKey)) != p.Pub {
				fail(w, 409, "this approver key does not match the public key the proxy trusts")
				return
			}
			lim.fails = 0
			if err := p.Switches.Set(rule, true, signer); err != nil {
				fail(w, 500, err.Error())
				return
			}
		default:
			fail(w, 404, "verb must be enable|disable")
			return
		}
		j(w, 200, map[string]string{"state": p.Switches.Status(rule)})
	})
}
