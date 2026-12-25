package server

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"golalink/internal/protocol"
	"golalink/internal/voice"
	"golalink/internal/webhook"

	"github.com/gorilla/websocket"
)

// WebSocket close codes sent to a bot the admin API removes.
const (
	closeAdminDisconnect = 4000
	closeAdminSuspended  = 4003
)

type suspension struct {
	reason  string
	created time.Time
	until   time.Time
}

func (v suspension) active(now time.Time) bool {
	return v.until.IsZero() || now.Before(v.until)
}

func (v suspension) object(user string) protocol.Object {
	var until any
	if !v.until.IsZero() {
		until = v.until.UnixMilli()
	}
	return protocol.Object{
		"userId":    user,
		"reason":    v.reason,
		"createdAt": v.created.UnixMilli(),
		"until":     until,
	}
}

// authorizeAdmin guards the admin routes with the admin key. A node without
// one answers as if the routes did not exist, so they cannot be probed.
func (s *Server) authorizeAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.config.AdminKey == "" {
			s.fail(w, r, http.StatusNotFound, "route not found")
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(s.config.AdminKey)) != 1 {
			s.fail(w, r, http.StatusUnauthorized, "invalid authorization")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// authorizeShared accepts the admin key as well as the node password. An unset
// admin key never matches, or a request without credentials would pass.
func (s *Server) authorizeShared(next http.Handler) http.Handler {
	node := s.authorize(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.config.AdminKey != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(s.config.AdminKey)) == 1 {
			next.ServeHTTP(w, r)
			return
		}
		node.ServeHTTP(w, r)
	})
}

func (s *Server) adminRoutes() {
	register := func(pattern string, handler http.HandlerFunc) {
		s.mux.Handle(pattern, s.authorizeAdmin(handler))
	}
	register("GET /v4/admin/bots", s.adminListBots)
	register("POST /v4/admin/bots/{userId}/disconnect", s.adminDisconnectBot)
	register("GET /v4/admin/suspensions", s.adminListSuspensions)
	register("PUT /v4/admin/suspensions/{userId}", s.adminSuspend)
	register("DELETE /v4/admin/suspensions/{userId}", s.adminUnsuspend)
}

// suspended reports whether a bot is barred from opening a session that has run out.
func (s *Server) suspended(user string) (suspension, bool) {
	s.suspendMu.Lock()
	defer s.suspendMu.Unlock()
	v, ok := s.suspensions[user]
	if !ok {
		return suspension{}, false
	}
	if !v.active(time.Now()) {
		delete(s.suspensions, user)
		return suspension{}, false
	}
	return v, true
}

// disconnectUser closes every session the bot holds, connected or waiting to resume, and destroys its players.
func (s *Server) disconnectUser(user string, code int, reason string) int {
	s.mu.Lock()
	var victims []*session
	for id, v := range s.sessions {
		if v.user == user {
			delete(s.sessions, id)
			victims = append(victims, v)
		}
	}
	s.cleanup.Add(len(victims))
	s.mu.Unlock()
	for _, v := range victims {
		v.mu.Lock()
		if !v.closed {
			v.closeCode, v.closeReason = code, reason
		}
		c := v.conn
		players := len(v.players)
		v.mu.Unlock()
		if c != nil {
			// WriteControl may run alongside the session's writer.
			_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
		}
		v.destroy()
		s.cleanup.Done()
		s.deps.Logger.Info("session closed by admin", "sessionId", v.id, "userId", user, "players", players, "reason", reason)
	}
	if len(victims) > 0 {
		s.requestReport()
	}
	return len(victims)
}

func (s *Server) adminListBots(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	sessions := make([]*session, 0, len(s.sessions))
	for _, v := range s.sessions {
		sessions = append(sessions, v)
	}
	s.mu.Unlock()
	byUser := map[string][]protocol.Object{}
	for _, v := range sessions {
		v.mu.Lock()
		if v.closed {
			v.mu.Unlock()
			continue
		}
		byUser[v.user] = append(byUser[v.user], protocol.Object{
			"sessionId": v.id,
			"connected": v.connected,
			"resuming":  v.resuming,
			"timeout":   v.timeout,
			"players":   len(v.players),
		})
		v.mu.Unlock()
	}
	users := make([]string, 0, len(byUser))
	for user := range byUser {
		users = append(users, user)
	}
	slices.Sort(users)
	out := make([]protocol.Object, 0, len(users))
	for _, user := range users {
		_, suspended := s.suspended(user)
		out = append(out, protocol.Object{"userId": user, "suspended": suspended, "sessions": byUser[user]})
	}
	s.json(w, http.StatusOK, out)
}

func (s *Server) adminDisconnectBot(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("userId")
	if !voice.ValidID(user) {
		s.fail(w, r, http.StatusBadRequest, "invalid user ID")
		return
	}
	n := s.disconnectUser(user, closeAdminDisconnect, "disconnected by admin")
	s.notify(webhook.AdminDisconnectType, protocol.Object{"userId": user, "disconnectedSessions": n})
	if n != 0 {
		s.json(w, http.StatusOK, protocol.Object{"userId": user, "disconnectedSessions": n})
	}
	s.json(w, http.StatusNotFound, protocol.Object{"userId": user, "disconnectedSessions": n})
}

func (s *Server) adminListSuspensions(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	s.suspendMu.Lock()
	users := make([]string, 0, len(s.suspensions))
	for user, v := range s.suspensions {
		if !v.active(now) {
			delete(s.suspensions, user)
			continue
		}
		users = append(users, user)
	}
	slices.Sort(users)
	out := make([]protocol.Object, 0, len(users))
	for _, user := range users {
		out = append(out, s.suspensions[user].object(user))
	}
	s.suspendMu.Unlock()
	s.json(w, http.StatusOK, out)
}

// adminSuspend bars a bot from the node and closes what it already holds.
func (s *Server) adminSuspend(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("userId")
	if !voice.ValidID(user) {
		s.fail(w, r, http.StatusBadRequest, "invalid user ID")
		return
	}
	var body struct {
		DurationSeconds int64  `json:"durationSeconds"`
		Reason          string `json:"reason"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<16))
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		d := json.NewDecoder(strings.NewReader(string(raw)))
		d.DisallowUnknownFields()
		if err := d.Decode(&body); err != nil {
			s.fail(w, r, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
	}
	if body.DurationSeconds < 0 || body.DurationSeconds > 365*24*3600 {
		s.fail(w, r, http.StatusBadRequest, "durationSeconds must be 0..31536000")
		return
	}
	if len(body.Reason) > 200 {
		s.fail(w, r, http.StatusBadRequest, "reason must be at most 200 bytes")
		return
	}
	now := time.Now()
	v := suspension{reason: body.Reason, created: now}
	if body.DurationSeconds > 0 {
		v.until = now.Add(time.Duration(body.DurationSeconds) * time.Second)
	}
	s.suspendMu.Lock()
	s.suspensions[user] = v
	s.suspendMu.Unlock()
	reason := "suspended by admin"
	if body.Reason != "" {
		reason += ": " + body.Reason
	}
	// The close reason of a WebSocket frame is limited to 123 bytes.
	if len(reason) > 123 {
		reason = strings.ToValidUTF8(reason[:123], "")
	}
	n := s.disconnectUser(user, closeAdminSuspended, reason)
	s.deps.Logger.Warn("bot suspended", "userId", user, "reason", body.Reason, "durationSeconds", body.DurationSeconds, "disconnectedSessions", n)
	out := v.object(user)
	out["disconnectedSessions"] = n
	event := v.object(user)
	event["disconnectedSessions"] = n
	s.notify(webhook.AdminSuspendType, event)
	s.json(w, http.StatusOK, out)
}

func (s *Server) adminUnsuspend(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("userId")
	s.suspendMu.Lock()
	v, ok := s.suspensions[user]
	delete(s.suspensions, user)
	s.suspendMu.Unlock()
	if !ok || !v.active(time.Now()) {
		s.fail(w, r, http.StatusNotFound, "bot is not suspended")
		return
	}
	s.deps.Logger.Info("bot suspension lifted", "userId", user)
	s.notify(webhook.AdminUnsuspendType, protocol.Object{"userId": user})
	w.WriteHeader(http.StatusNoContent)
}
