// Package verify tries the undo of one rule on a test account: it creates its own data, runs the
// action through the proxy engine, undoes it and compares the state before and after.
package verify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/proxy"
	"github.com/tony140600/epimetheus/internal/rules"
	"github.com/tony140600/epimetheus/internal/saga"
)

// Test describes one trial.
type Test struct {
	Rule     *rules.Rule
	Service  string      // the upstream name, e.g. github
	BaseURL  string      // e.g. https://api.github.com
	Header   http.Header // credentials of the test account
	Create   string      // collection path that creates the test data; empty for a POST rule
	CreateIn string      // JSON body of the creation
	Action   string      // path of the call under test; {{created.FIELD}} names the test data
	Body     string
	Ignore   []string // fields that may differ, besides updated_at
}

type target struct {
	t   Test
	ctx context.Context
}

// call sends one request and returns status and decoded JSON.
func (x target) call(base, method, path, body string, h http.Header) (int, any, error) {
	req, err := http.NewRequestWithContext(x.ctx, method, strings.TrimRight(base, "/")+path, strings.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header = h.Clone()
	if req.Header == nil {
		req.Header = http.Header{}
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	var v any
	d := json.NewDecoder(io.LimitReader(res.Body, 8<<20))
	d.UseNumber()
	_ = d.Decode(&v)
	return res.StatusCode, v, nil
}

func (x target) get(path string) (int, any, error) {
	return x.call(x.t.BaseURL, "GET", path, "", x.t.Header)
}

// Run returns nil only if the undo brought back the earlier state.
func Run(ctx context.Context, t Test, log func(string, ...any)) (err error) {
	x := target{t, ctx}
	r := t.Rule
	if r.Tool != "" || r.Compensate == nil || r.Compensate.Strategy != "http_inverse" {
		return errors.New("only HTTP rules with an inverse can be tried")
	}
	creation := r.Method == "POST" && t.Create == ""
	action := t.Action
	if !strings.HasPrefix(action, "/") {
		return errors.New("--action must be a path starting with /")
	}
	if !creation {
		// Only data made for this trial may be touched.
		// The item may live at another address than the collection it was created in
		// (/issues/1/comments and /issues/comments/ID): both must name the same collection.
		parent, rest, ok := strings.Cut(action, "/{{created.")
		field, ok2 := strings.CutSuffix(rest, "}}")
		if !strings.HasPrefix(t.Create, "/") || !ok || !ok2 || strings.ContainsAny(field, "/{}?") ||
			lastSegment(parent) != lastSegment(t.Create) {
			return errors.New("give --create /…/things and --action /…/things/{{created.FIELD}}, so that only the test data is touched")
		}
		status, made, err := x.call(t.BaseURL, "POST", t.Create, t.CreateIn, t.Header)
		if err != nil {
			return err
		}
		if status/100 != 2 {
			return fmt.Errorf("could not create the test data: status %d %v", status, made)
		}
		v, ok := rules.Lookup(made, field)
		if !ok {
			return fmt.Errorf("test data created, but its answer has no %q: delete it by hand", field)
		}
		if action, err = rules.RenderURL(action, map[string]any{"created": made}); err != nil {
			return fmt.Errorf("test data %v created, delete it by hand: %w", v, err)
		}
		log("test data created: %s", action)
		// Before writing to or deleting anything there, make sure it is what was just made.
		if parent != strings.TrimRight(t.Create, "/") {
			status, got, err := x.get(action)
			want, has := rules.Lookup(made, "id")
			id, has2 := rules.Lookup(got, "id")
			if err != nil || status != 200 || !has || !has2 || fmt.Sprint(id) != fmt.Sprint(want) {
				return fmt.Errorf("%s is not the test data just created (status %d): nothing was changed there; remove the test data by hand", action, status)
			}
		}
		defer func() { // remove what we made, whatever happened
			status, _, e := x.call(t.BaseURL, "DELETE", action, "", t.Header)
			if e != nil || status/100 != 2 && status != 404 {
				log("WARNING: could not delete the test data %s: remove it by hand", action)
			}
		}()
	}

	var before any
	if !creation {
		status, v, err := x.get(action)
		if err != nil || status != 200 {
			return fmt.Errorf("cannot read the test data before the call (status %d) %v", status, err)
		}
		before = v
	}

	dir, err := os.MkdirTemp("", "epimetheus-verify")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	st, err := ledger.Open(dir)
	if err != nil {
		return err
	}
	defer st.Close()
	eng, err := proxy.New(proxy.Config{Store: st, Rules: &rules.RuleSet{Rules: []*rules.Rule{r}}, Mode: "live",
		Upstreams: map[string]string{t.Service: t.BaseURL}})
	if err != nil {
		return err
	}
	srv := httptest.NewServer(eng)
	defer srv.Close()
	status, answer, err := x.call(srv.URL+"/"+t.Service, r.Method, action, t.Body, t.Header)
	if err != nil || status/100 != 2 {
		return fmt.Errorf("the call under test failed: status %d %v %v", status, answer, err)
	}
	srv.Close() // the proxy records the call after answering: wait for it to finish
	log("call done: %s %s -> %d", r.Method, action, status)

	run := st.Runs()[0]
	br := st.Branches(run.ID)[0]
	evs := st.Events(br.ID)
	if len(evs) == 0 {
		return errors.New("the proxy did not record the call")
	}
	c := evs[len(evs)-1].Compensation
	if c == nil || c.Status != "READY" {
		why := "the rule did not match, or its undo could not be built"
		if c != nil && c.Note != "" {
			why = c.Note
		}
		if creation {
			why += " (delete what was just created by hand)"
		}
		return errors.New(why)
	}

	read := action
	if creation {
		if c.Method != "DELETE" {
			return errors.New("a creation can be tried only if its undo is a DELETE; delete the test data by hand")
		}
		read = strings.TrimPrefix(c.URL, strings.TrimRight(t.BaseURL, "/"))
		if status, _, err := x.get(read); err != nil || status != 200 {
			return fmt.Errorf("cannot read what was created at %s (status %d): delete it by hand", read, status)
		}
	} else {
		status, after, err := x.get(read)
		if err != nil {
			return err
		}
		if status == 200 && len(diff("", before, after, t.Ignore)) == 0 {
			return errors.New("the call changed nothing, so the trial proves nothing: use a body that changes a value")
		}
	}

	rep, err := saga.Rollback(ctx, st, run, br, saga.Options{Apply: true})
	if err != nil {
		return err
	}
	for _, it := range rep.Items {
		if it.Status != saga.StExecuted {
			return fmt.Errorf("the undo failed: %s %s", it.Status, it.Detail)
		}
	}
	log("undo sent: %s", rep.Status)

	status, after, err := x.get(read)
	if err != nil {
		return err
	}
	if creation {
		if status != 404 && status != 410 {
			return fmt.Errorf("after the undo %s still answers %d", read, status)
		}
		return nil
	}
	if status != 200 {
		return fmt.Errorf("after the undo the test data cannot be read (status %d)", status)
	}
	if d := diff("", before, after, t.Ignore); len(d) > 0 {
		return fmt.Errorf("the state differs after the undo:\n  %s", strings.Join(d, "\n  "))
	}
	return nil
}

func lastSegment(path string) string {
	p := strings.TrimRight(path, "/")
	return p[strings.LastIndex(p, "/")+1:]
}

// diff lists the fields that are not equal.
func diff(path string, a, b any, ignore []string) []string {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if !aok || !bok {
		if reflect.DeepEqual(a, b) {
			return nil
		}
		x, _ := json.Marshal(a)
		y, _ := json.Marshal(b)
		return []string{fmt.Sprintf("%s: before %.80s, after %.80s", path, x, y)}
	}
	keys := map[string]bool{}
	for k := range am {
		keys[k] = true
	}
	for k := range bm {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		if k != "updated_at" && !slices.Contains(ignore, k) {
			out = append(out, diff(strings.TrimPrefix(path+"."+k, "."), am[k], bm[k], ignore)...)
		}
	}
	sort.Strings(out)
	return out
}
