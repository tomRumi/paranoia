package store

import "strings"

// CriterionID is the one form of a criterion's id: as typed by a checker it may carry space of any kind around it, or be in another case.
func CriterionID(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }
