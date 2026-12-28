package main

import "testing"

func TestOnlyListedUpstreams(t *testing.T) {
	m, err := parseUpstreams(multi{"github", "x=https://x.example"}, true)
	if err != nil || len(m) != 2 || m["github"] != "https://api.github.com" || m["sendgrid"] != "" {
		t.Fatalf("%v %v", m, err)
	}
	if _, err := parseUpstreams(nil, true); err == nil {
		t.Fatal("an empty allow list must be refused")
	}
	if m, err := parseUpstreams(nil, false); err != nil || m["sendgrid"] == "" {
		t.Fatalf("defaults stay without the flag: %v %v", m, err)
	}
	if _, err := parseUpstreams(multi{"nope"}, false); err == nil {
		t.Fatal("an unknown name without URL must be refused")
	}
}
