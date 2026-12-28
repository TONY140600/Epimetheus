package main

import (
	"errors"
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/tony140600/epimetheus/internal/ledger"
	"github.com/tony140600/epimetheus/internal/report"
)

func cmdCompare(args []string) error {
	var c common
	fs := newFS("compare", &c)
	priceIn := fs.Float64("price-in", 0, "your price per million input tokens, to estimate cost")
	priceOut := fs.Float64("price-out", 0, "your price per million output tokens")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errors.New("usage: epimetheus compare <run|branch> <run|branch> [--price-in N --price-out N]")
	}
	st, err := ledger.Open(c.dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	var br [2]*ledger.Branch
	for i, ref := range pos {
		if _, br[i], err = st.ResolveRef(ref); err != nil {
			return err
		}
	}
	r := report.Compare(pos[0], st.History(br[0].ID), pos[1], st.History(br[1].ID), *priceIn, *priceOut)
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 3, ' ', 0)
	row := func(label string, f func(report.Side) any) {
		fmt.Fprintf(w, "%s\t%v\t%v\n", label, f(r[0]), f(r[1]))
	}
	row("", func(s report.Side) any { return s.Name })
	row("calls", func(s report.Side) any { return s.Calls })
	row("writes", func(s report.Side) any { return s.Writes })
	row("errors", func(s report.Side) any { return s.Errors })
	row("stopped", func(s report.Side) any { return s.Stopped })
	row("tokens in", func(s report.Side) any { return s.TokensIn })
	row("tokens out", func(s report.Side) any { return s.TokensOut })
	row("latency ms", func(s report.Side) any { return s.LatencyMS })
	if *priceIn > 0 || *priceOut > 0 {
		row("estimated cost", func(s report.Side) any { return fmt.Sprintf("%.4f", s.Cost) })
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, s := range r {
		fmt.Printf("\nonly in %s:\n", s.Name)
		for _, call := range s.Only {
			fmt.Println("  " + call)
		}
		if len(s.Only) == 0 {
			fmt.Println("  (nothing)")
		}
	}
	return nil
}
