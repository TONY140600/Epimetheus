package main

import (
	"errors"
	"time"

	"github.com/tony140600/epimetheus/internal/notify"
)

// cmdNotify watches a data folder from the host, for a proxy that runs in a container.
func cmdNotify(args []string) error {
	var c common
	f := newFS("notify", &c)
	rulesPath := f.String("rules", "", "your rules, for the inspector button")
	test := f.Bool("test", false, "send one notification and exit")
	pos, _, err := parse(f, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("usage: epimetheus notify [--data-dir DIR] [--rules DIR] [--test]")
	}
	if *test {
		if err := notify.Alerter(c.dataDir, *rulesPath)("Test: choose what to open."); err != nil {
			return err
		}
		logf("try the buttons, then press Ctrl+C")
		ctx, cancel := sigCtx()
		defer cancel()
		<-ctx.Done()
		return nil
	}
	st, err := openStore(c.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	ctx, cancel := sigCtx()
	defer cancel()
	logf("watching %s for actions that wait for you (Ctrl+C to stop)", c.dataDir)
	notify.Watch(ctx, st, 2*time.Second, notify.Alerter(st.Dir(), *rulesPath), notify.Desktop)
	return nil
}
