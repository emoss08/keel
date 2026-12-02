package render

import (
	"fmt"
	"strings"

	"github.com/emoss08/keel/keelcli/seedport"
)

// changeGlyphs are the symbols and tones of a row change: + inserted, ~ updated, - deleted.
var changeGlyphs = map[string]Glyph{
	seedport.Insert: {"+", OK},
	seedport.Update: {"~", Warn},
	seedport.Delete: {"-", Fail},
}

// SeedDiffText describes what each seed of a rolled back run would change: a line per seed that
// runs with its counts, then a line per changed row it reported (+ inserted, ~ updated with the
// changed columns, - deleted), and a closing summary.
func SeedDiffText(rs []seedport.Result, p Painter) string {
	var b strings.Builder
	var runs, changed int
	var inserted, updated, deleted int64
	for _, r := range rs {
		if !r.Ran && r.Err == nil {
			continue
		}
		runs++
		if r.Inserted+r.Updated+r.Deleted > 0 {
			changed++
		}
		inserted, updated, deleted = inserted+r.Inserted, updated+r.Updated, deleted+r.Deleted
		seedDiff(&b, r, p)
	}
	if runs == 0 {
		b.WriteString(p.Paint(OK, "Nothing to apply: no seed would run.") + "\n")
		return b.String()
	}
	summary := Plural(runs, "seed runs", "seeds run") + ", " + Count(int64(changed)) + " with changes"
	if c := Changes(inserted, updated, deleted); c != "" {
		summary += " (" + c + ")"
	}
	b.WriteString("\n" + p.Paint(Muted, summary+".") + "\n")
	return b.String()
}

// seedDiff writes one seed's block of a diff.
func seedDiff(b *strings.Builder, r seedport.Result, p Painter) {
	head := p.Paint(Strong, r.Seed.Name) + "  " + p.Paint(Muted, SeedKind(r.Seed)) + "  " +
		p.Paint(ReasonTone(r.Reason), Reason(r.Reason))
	b.WriteString(head + "\n")
	if r.Err != nil {
		b.WriteString("  " + p.Paint(Fail, "failed: "+OneLine(r.Err.Error())) + "\n")
		return
	}
	var parts []string
	if c := Changes(r.Inserted, r.Updated, r.Deleted); c != "" {
		parts = append(parts, fmt.Sprintf("%s inserted, %s updated, %s deleted", Count(r.Inserted),
			Count(r.Updated), Count(r.Deleted)))
	} else {
		parts = append(parts, "no changes")
	}
	if r.Tenants > 0 {
		parts = append(parts, Plural(r.Tenants, "tenant", "tenants"))
	}
	b.WriteString("  " + p.Paint(Muted, strings.Join(parts, " · ")) + "\n")
	for _, c := range r.Changes {
		g, ok := changeGlyphs[c.Action]
		if !ok {
			g = Glyph{"?", Muted}
		}
		line := g.Symbol + " " + c.Key
		if len(c.Columns) > 0 {
			line += " (" + strings.Join(c.Columns, ", ") + ")"
		}
		b.WriteString("  " + p.Paint(g.Tone, line) + "\n")
	}
	if r.Truncated {
		more := "more changes not listed"
		if n := r.Inserted + r.Updated + r.Deleted - int64(len(r.Changes)); n > 0 {
			more = Count(n) + " more"
		}
		b.WriteString("  " + p.Paint(Faint, "… "+more) + "\n")
	}
}

// SeedDiffJSON is the document of seed plan -diff.
func SeedDiffJSON(rs []seedport.Result) any {
	type change struct {
		Table   string   `json:"table"`
		Action  string   `json:"action"`
		Key     string   `json:"key"`
		Columns []string `json:"columns,omitempty"`
	}
	type result struct {
		JSONSeed
		Reason           JSONReason `json:"reason"`
		Ran              bool       `json:"ran"`
		Tenants          int        `json:"tenants,omitempty"`
		Rows             int64      `json:"rows"`
		Inserted         int64      `json:"inserted"`
		Updated          int64      `json:"updated"`
		Deleted          int64      `json:"deleted"`
		Changes          []change   `json:"changes,omitempty"`
		ChangesTruncated bool       `json:"changes_truncated,omitempty"`
		DurationMS       int64      `json:"duration_ms,omitempty"`
		Error            string     `json:"error,omitempty"`
	}
	out := make([]result, 0, len(rs))
	for _, r := range rs {
		var cs []change
		for _, c := range r.Changes {
			cs = append(cs, change{c.Table, c.Action, c.Key, c.Columns})
		}
		out = append(out, result{SeedJSON(r.Seed), ReasonJSON(r.Reason), r.Ran, r.Tenants, r.Rows, r.Inserted,
			r.Updated, r.Deleted, cs, r.Truncated, ms(r.Duration), errText(r.Err)})
	}
	return map[string]any{"seeds": out}
}
