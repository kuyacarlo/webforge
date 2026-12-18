package web

import (
	"fmt"
	"html/template"
	"strings"
	"time"

	"webforge/internal/core"
)

// now is swappable in tests.
var now = time.Now

var funcs = template.FuncMap{
	"tone":      tone,
	"status":    statusWord,
	"ago":       ago,
	"agoInline": agoInline,
	"initials":  initials,
	"gb":        func(mb int64) string { return trimFloat(float64(mb)/1024) + " GB" },
	"langDot":   langDot,
	"eq64":      func(a, b int64) bool { return a == b },
	"add":       func(a, b int) int { return a + b },
	"lower":     strings.ToLower,
	"title":     titleCase,
	"kind":      kindName,
	"trimScheme": func(u string) string {
		return strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	},
	"shortSHA": func(s string) string {
		if len(s) > 7 {
			return s[:7]
		}
		return s
	},
	"dict": func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	},
}

// tone picks the status pill colour class; in-progress states share "building".
func tone(s core.State) string {
	switch s {
	case core.StateRunning:
		return "tone-running"
	case core.StateStopped, core.StateDeleted:
		return "tone-stopped"
	case core.StateFailed:
		return "tone-failed"
	}
	return "tone-building"
}

func statusWord(s core.State) string {
	if s == core.StatePending {
		return "Building"
	}
	return titleCase(string(s))
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// ago renders a relative time the way the canvas does ("Now", "6 min ago", "Yesterday").
func ago(t time.Time) string {
	if t.IsZero() {
		return "Never"
	}
	d := now().Sub(t)
	switch {
	case d < time.Minute:
		return "Now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour && sameDay(t, now()):
		h := int(d.Hours())
		if h == 1 {
			return "1 hour ago"
		}
		return fmt.Sprintf("%d hours ago", h)
	case sameDay(t, now().AddDate(0, 0, -1)):
		return "Yesterday"
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24)+1)
	case d < 14*24*time.Hour:
		return "Last week"
	case t.Year() == now().Year():
		return t.Format("Jan 2")
	}
	return t.Format("Jan 2, 2006")
}

// agoInline is ago for mid-sentence use ("Updated yesterday"): relative
// phrases are lowercased, calendar dates keep their capital month.
func agoInline(t time.Time) string {
	s := ago(t)
	if s == "" || s[0] < 'A' || s[0] > 'Z' || strings.ContainsAny(s, "0123456789") && !strings.HasSuffix(s, "ago") {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// clock is the short timestamp on the Events tab.
func clock(t time.Time) string {
	switch {
	case sameDay(t, now()):
		return t.Format("15:04")
	case sameDay(t, now().AddDate(0, 0, -1)):
		return "Yesterday"
	}
	return t.Format("Jan 2")
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

func initials(name string) string {
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == ' ' || r == '.' || r == '_' })
	out := ""
	for _, p := range parts {
		if len(out) == 2 {
			break
		}
		out += strings.ToUpper(p[:1])
	}
	if out == "" {
		return "?"
	}
	return out
}

func trimFloat(f float64) string {
	s := fmt.Sprintf("%.1f", f)
	return strings.TrimSuffix(s, ".0")
}

// machineSpec is "4 vCPU · 8 GB" for a size key, or the key itself if unknown.
func machineSpec(ms []core.MachineOption, key string) string {
	for _, m := range ms {
		if m.Key == key {
			return specOf(m)
		}
	}
	return key
}

func specOf(m core.MachineOption) string {
	return fmt.Sprintf("%s vCPU · %s GB", trimFloat(m.CPUs), trimFloat(float64(m.MemoryMB)/1024))
}

func langDot(lang string) string {
	switch lang {
	case "TypeScript", "JavaScript":
		return "bg-lang-ts"
	case "Go":
		return "bg-lang-go"
	case "Python":
		return "bg-lang-py"
	case "Rust":
		return "bg-lang-rs"
	case "C++", "C":
		return "bg-lang-cpp"
	case "Shell":
		return "bg-lang-sh"
	}
	return "bg-text-3"
}

// active reports the states counted under the dashboard "Active" filter.
func active(s core.State) bool {
	switch s {
	case core.StateStopped, core.StateFailed, core.StateDeleted:
		return false
	}
	return true
}

func transitional(s core.State) bool {
	switch s {
	case core.StatePending, core.StateBuilding, core.StateStarting, core.StateStopping, core.StateDeleting:
		return true
	}
	return false
}
