package domain

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	RoleAdmin  = "admin"
	RoleClient = "client"

	StatusActive    = "active"
	StatusPaused    = "paused"
	StatusCompleted = "completed"
	StatusArchived  = "archived"

	TaskBacklog = "backlog"
	TaskDoing   = "doing"
	TaskTesting = "testing"
	TaskDone    = "done"
)

var TaskStatuses = []string{TaskBacklog, TaskDoing, TaskTesting, TaskDone}

var TaskStatusLabels = map[string]string{
	TaskBacklog: "Backlog",
	TaskDoing:   "En Curso",
	TaskTesting: "Testeo",
	TaskDone:    "Terminado",
}

var ProjectStatusLabels = map[string]string{
	StatusActive:    "Activo",
	StatusPaused:    "En pausa",
	StatusCompleted: "Completado",
	StatusArchived:  "Archivado",
}

func Now() string {
	return time.Now().UTC().Format(time.RFC3339)
}

func ParseTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z", "2006-01-02", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// mesesES keeps the interface in Spanish; the default "02 Jan 2006" layout
// produced "29 Oct 2026" in an otherwise Spanish UI.
var mesesES = [12]string{"ene", "feb", "mar", "abr", "may", "jun", "jul", "ago", "sep", "oct", "nov", "dic"}

func FormatDate(s string) string {
	t, ok := ParseTime(s)
	if !ok {
		return "—"
	}
	l := t.Local()
	return fmt.Sprintf("%02d %s %d", l.Day(), mesesES[int(l.Month())-1], l.Year())
}

func FormatDateTime(s string) string {
	t, ok := ParseTime(s)
	if !ok {
		return "—"
	}
	l := t.Local()
	return fmt.Sprintf("%02d %s %d %s", l.Day(), mesesES[int(l.Month())-1], l.Year(), l.Format("15:04"))
}

func IsValidTaskStatus(s string) bool {
	for _, v := range TaskStatuses {
		if v == s {
			return true
		}
	}
	return false
}

func Money(amount float64, currency string) string {
	if currency == "" {
		currency = "MXN"
	}
	symbol := map[string]string{"USD": "$", "EUR": "€", "ARS": "$", "MXN": "MX$", "COP": "$"}[currency]
	if symbol == "" {
		symbol = currency + " "
	}
	return symbol + groupThousands(amount)
}

// groupThousands renders 15000.5 as "15,000.50", which is how amounts are written
// in Mexico. strconv alone produced "MX$15000.50".
func groupThousands(v float64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	whole, decimals, _ := strings.Cut(strconv.FormatFloat(v, 'f', 2, 64), ".")
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := b.String() + "." + decimals
	if neg {
		out = "-" + out
	}
	return out
}

func StatusBadgeClass(status string) string {
	switch status {
	case StatusActive, TaskDone:
		return "border-emerald-400/30 bg-emerald-400/10 text-emerald-300 shadow-[0_0_12px_rgba(52,211,153,0.12)]"
	case StatusPaused, TaskDoing:
		return "border-amber-400/30 bg-amber-400/10 text-amber-300 shadow-[0_0_12px_rgba(251,191,36,0.12)]"
	case StatusCompleted, TaskTesting:
		return "border-sky-400/30 bg-sky-400/10 text-sky-300 shadow-[0_0_12px_rgba(56,189,248,0.12)]"
	case StatusArchived, TaskBacklog:
		return "border-purple-400/25 bg-purple-500/10 text-purple-200"
	default:
		return "border-purple-400/25 bg-purple-500/10 text-purple-200"
	}
}

func Slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case r == ' ' || r == '-' || r == '_' || r == '.':
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "archivo"
	}
	return out
}

func Truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func FormatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
