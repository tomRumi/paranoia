package chat

import (
	"errors"
	"net/http"
	"strconv"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/web/core"
)

var errDeleted = errors.New("This session was deleted. Send starts a new session with what is in the field.")

// gone answers a thread's own request (send, Stop, End, the poll) for a session that is not there any more, and reports whether it did. The thread says so and keeps what was typed; a
// session of somebody else gets the same answer, so it says nothing about what exists. The answer is 200 because app.js leaves a refused answer out of the page.
func (c *C) gone(w http.ResponseWriter, r *http.Request, u *core.User) bool {
	agent := r.PathValue("agent")
	id, err := strconv.ParseInt(r.PathValue("chat"), 10, 64)
	if r.Header.Get("HX-Request") != "true" || err != nil || !u.CanDecide() || !c.known(r.Context(), agent) || !errors.Is(c.Chats.Owns(r.Context(), id, agent, u.ID, u.MoveRole()), chat.ErrNotYours) {
		return false
	}
	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(c.render("gone", ThreadVM{Agent: agent, ChatID: id, X: prefix(r)})))
		return true
	}
	uploads(w, r, c.maxUpload()) // bounds the body before its text is read; its pictures stay in the browser's field
	if prefix(r) == "" {
		w.Header().Set("HX-Push-Url", "/chat/"+agent+"/new")
	}
	c.writeThread(w, r, u, agent, 0, errDeleted, threadDid{})
	return true
}
