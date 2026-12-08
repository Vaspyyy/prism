package recap

import (
	"fmt"
	"strings"

	prismrepo "github.com/Vaspyyy/prism/repo"
	"github.com/Vaspyyy/prism/report"
	"github.com/Vaspyyy/prism/tools/recap/internal/analyze"
	"github.com/Vaspyyy/prism/tools/recap/internal/gitx"
	"github.com/Vaspyyy/prism/tools/recap/internal/render"
	toolseek "github.com/Vaspyyy/prism/tools/seek"
)

// CommitSymbolSummary returns the short commit title and changed symbol refs
// for a single commit rev in the current repository. Used in-process by
// `crux bisect` to report which symbol broke the build/test.
func CommitSymbolSummary(rev string) (shortHash, title string, symbols []string, err error) {
	top, err := gitx.Toplevel()
	if err != nil {
		return "", "", nil, err
	}
	cm, err := gitx.ShowCommit(rev)
	if err != nil {
		return "", "", nil, err
	}
	comp := gitx.CommitComparison(cm, nil)
	files, _, err := collect(top, comp, false)
	if err != nil {
		return cm.Short, cm.Subject, nil, err
	}
	for _, f := range files {
		for _, ch := range f.Changes {
			refStr := f.Path + ":" + ch.RefName()
			tag := ch.What
			if ch.OldSig != "" {
				tag += ", sig changed"
			}
			symbols = append(symbols, fmt.Sprintf("%s (%s %s)", refStr, tag, ch.Kind))
		}
	}
	return cm.Short, cm.Subject, symbols, nil
}

type recapImpactItem struct {
	Ref              string                  `json:"ref"`
	What             string                  `json:"what"`
	Kind             string                  `json:"kind"`
	SigChanged       bool                    `json:"sig_changed"`
	OldSig           string                  `json:"old_sig,omitempty"`
	NewSig           string                  `json:"new_sig,omitempty"`
	Callers          []toolseek.ImpactCaller `json:"callers"`
	UnupdatedCallers []toolseek.ImpactCaller `json:"unupdated_callers,omitempty"`
	Impls            []toolseek.ImpactImpl   `json:"impls,omitempty"`
	Tests            []string                `json:"tests"`
}

type recapImpactResult struct {
	Compare string            `json:"compare"`
	Items   []recapImpactItem `json:"items"`
}

// runImpact enriches recap's diff with in-process seek.AnalyzeImpact for every
// changed/renamed symbol: signature changes, un-updated callers, and tests
// mentioning each changed symbol (plus exact `next: crux ...` rerun commands).
func (c *cli) runImpact(info *prismrepo.Info, comp *gitx.Comparison, files []*analyze.File, color bool) int {
	changedFiles := map[string]bool{}
	changedSyms := map[string]bool{}
	type symMeta struct {
		refStr string
		ch     analyze.Change
	}
	var targets []symMeta
	var targetRefs []string
	for _, f := range files {
		changedFiles[f.Path] = true
		for _, ch := range f.Changes {
			if ch.What == "removed" {
				continue
			}
			r := f.Path + ":" + ch.RefName()
			changedSyms[r] = true
			// Cap per-run impact queries to keep huge diffs fast.
			if len(targets) < 30 {
				targets = append(targets, symMeta{refStr: r, ch: ch})
				targetRefs = append(targetRefs, r)
			}
		}
	}

	var reports []toolseek.ImpactReport
	if len(targetRefs) > 0 && info != nil {
		var err error
		reports, err = toolseek.AnalyzeImpact(info, targetRefs, nil)
		if err != nil {
			return c.fail(failed(err.Error()))
		}
	}
	byTarget := make(map[string]toolseek.ImpactReport, len(reports))
	for _, r := range reports {
		byTarget[r.Target] = r
	}

	items := make([]recapImpactItem, 0, len(targets))
	var next []report.Next
	seenNext := map[string]bool{}
	for _, tm := range targets {
		rep := byTarget[tm.refStr]
		sigChanged := tm.ch.OldSig != ""
		var unupdated []toolseek.ImpactCaller
		for _, caller := range rep.Callers {
			if !changedSyms[caller.Ref] && !changedFiles[caller.Path] {
				unupdated = append(unupdated, caller)
			}
		}
		item := recapImpactItem{
			Ref:              tm.refStr,
			What:             tm.ch.What,
			Kind:             tm.ch.Kind,
			SigChanged:       sigChanged,
			OldSig:           tm.ch.OldSig,
			NewSig:           tm.ch.NewSig,
			Callers:          rep.Callers,
			UnupdatedCallers: unupdated,
			Impls:            rep.Impls,
			Tests:            rep.Tests,
		}
		if item.Callers == nil {
			item.Callers = []toolseek.ImpactCaller{}
		}
		if item.Tests == nil {
			item.Tests = []string{}
		}
		items = append(items, item)
		for _, n := range rep.Next {
			if !seenNext[n.Cmd] && len(next) < report.MaxNext {
				seenNext[n.Cmd] = true
				next = append(next, n)
			}
		}
	}
	c.next = next

	if c.json {
		e := c.envelope()
		e.Result = recapImpactResult{Compare: comp.Describe(), Items: items}
		e.Context = c.st.Context()
		e.Next = next
		report.Write(c.out, e)
		return 0
	}

	out := c.out
	fmt.Fprintf(out, "%s%s\n", bold("recap --impact: "+comp.Describe()+": ", color), render.Summary(files, color))
	if len(items) == 0 {
		fmt.Fprintln(out, "  no changed symbols with impact")
		return 0
	}
	for _, it := range items {
		sigTag := ""
		if it.SigChanged {
			sigTag = " [signature changed]"
		}
		fmt.Fprintf(out, "\n%s (%s %s)%s — %d callers (%d un-updated), %d test mentions\n",
			bold(it.Ref, color), it.What, it.Kind, sigTag,
			len(it.Callers), len(it.UnupdatedCallers), len(it.Tests))
		if it.SigChanged {
			fmt.Fprintf(out, "  - %s\n  + %s\n", it.OldSig, it.NewSig)
		}
		if len(it.UnupdatedCallers) > 0 {
			label := "un-updated callers"
			if !it.SigChanged {
				label = "callers outside diff"
			}
			fmt.Fprintf(out, "  %s (%d):\n", label, len(it.UnupdatedCallers))
			for i, uc := range it.UnupdatedCallers {
				if i >= 8 {
					fmt.Fprintf(out, "    … +%d more\n", len(it.UnupdatedCallers)-i)
					break
				}
				fmt.Fprintf(out, "    %s (L%d)  %s\n", uc.Ref, uc.Line, uc.Text)
			}
		}
		if len(it.Impls) > 0 {
			fmt.Fprintf(out, "  implementations (%d):\n", len(it.Impls))
			for i, im := range it.Impls {
				if i >= 6 {
					fmt.Fprintf(out, "    … +%d more\n", len(it.Impls)-i)
					break
				}
				fmt.Fprintf(out, "    %s  %s\n", im.Ref, im.Sig)
			}
		}
		if len(it.Tests) > 0 {
			fmt.Fprintf(out, "  tests mentioning it (%d): %s\n", len(it.Tests), strings.Join(it.Tests[:min(len(it.Tests), 6)], ", "))
		}
	}
	return 0
}
