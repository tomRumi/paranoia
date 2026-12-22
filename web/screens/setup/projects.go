package setup

// The project pages' own lookup of a project by its path (the Settings, Pause and Limits pages moved to projsettings.go and buildlimits.go).

import "net/http"

// projectID is the unarchived project the path names (the project pages' own lookup; the instructions page asks the service).
func (s *S) projectID(r *http.Request) (int64, string, bool) {
	var id int64
	err := s.DB.QueryRow(r.Context(), `SELECT id FROM ao.projects WHERE slug=$1 AND archived_at IS NULL`, r.PathValue("slug")).Scan(&id)
	return id, r.PathValue("slug"), err == nil
}
