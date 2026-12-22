package core

import "time"

// Stamp is the one way a screen says a moment: UTC, always labeled ("Nov 22, 11:18 UTC"; with seconds "Nov 22, 11:18:05 UTC"). A page never shows the server's own zone, so two pages
// never give one moment as two different times.
func Stamp(t time.Time, seconds bool) string {
	if seconds {
		return t.UTC().Format("Jan 2, 15:04:05 UTC")
	}
	return t.UTC().Format("Jan 2, 15:04 UTC")
}
