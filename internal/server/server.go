package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"phone-agent/internal/app"
	"phone-agent/internal/domain"
	"phone-agent/internal/store"
)

const cookieName = "phone_agent_session"

type Config struct {
	PublicURL string
	Secure    bool
	DevLAN    bool
}

type Server struct {
	manager *app.Manager
	store   *store.Store
	config  Config
	mux     *http.ServeMux
	static  http.Handler
	upgrade websocket.Upgrader
	sockets socketRegistry
}

type socketRegistry struct {
	mu          sync.Mutex
	connections map[string]map[*websocket.Conn]struct{}
}

func (r *socketRegistry) add(deviceID string, connection *websocket.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.connections == nil {
		r.connections = make(map[string]map[*websocket.Conn]struct{})
	}
	if r.connections[deviceID] == nil {
		r.connections[deviceID] = make(map[*websocket.Conn]struct{})
	}
	r.connections[deviceID][connection] = struct{}{}
}

func (r *socketRegistry) remove(deviceID string, connection *websocket.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.connections[deviceID], connection)
	if len(r.connections[deviceID]) == 0 {
		delete(r.connections, deviceID)
	}
}

func (r *socketRegistry) disconnectDevice(deviceID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for connection := range r.connections[deviceID] {
		_ = connection.Close()
	}
	delete(r.connections, deviceID)
}

func (s *Server) DisconnectDevice(deviceID string) {
	s.sockets.disconnectDevice(deviceID)
}

func New(st *store.Store, manager *app.Manager, config Config, static http.Handler) *Server {
	s := &Server{
		manager: manager, store: st, config: config, mux: http.NewServeMux(), static: static,
		upgrade: websocket.Upgrader{
			ReadBufferSize: 4096, WriteBufferSize: 4096,
			CheckOrigin: func(r *http.Request) bool { return true },
		},
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			s.mux.ServeHTTP(w, r)
			return
		}
		if s.static == nil {
			http.NotFound(w, r)
			return
		}
		s.static.ServeHTTP(w, r)
	}))
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connectSource := "'self' wss:"
		if s.config.DevLAN {
			connectSource = "'self' " + strings.Replace(s.config.PublicURL, "http://", "ws://", 1)
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src "+connectSource+"; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) routes() {
	s.mux.HandleFunc("POST /api/pair", s.pair)
	s.mux.Handle("GET /api/me", s.auth(http.HandlerFunc(s.me)))
	s.mux.Handle("GET /api/providers", s.auth(http.HandlerFunc(s.providers)))
	s.mux.Handle("GET /api/workspaces", s.auth(http.HandlerFunc(s.workspaces)))
	s.mux.Handle("POST /api/workspaces", s.authMutation(http.HandlerFunc(s.addWorkspace)))
	s.mux.Handle("GET /api/sessions", s.auth(http.HandlerFunc(s.sessions)))
	s.mux.Handle("POST /api/sessions", s.authMutation(http.HandlerFunc(s.createSession)))
	s.mux.Handle("POST /api/sessions/{id}/resume", s.authMutation(http.HandlerFunc(s.resumeSession)))
	s.mux.Handle("GET /api/sessions/{id}", s.auth(http.HandlerFunc(s.session)))
	s.mux.Handle("GET /api/sessions/{id}/changes", s.auth(http.HandlerFunc(s.changes)))
	s.mux.Handle("POST /api/sessions/{id}/control", s.authMutation(http.HandlerFunc(s.control)))
	s.mux.Handle("POST /api/sessions/{id}/commands", s.authMutation(http.HandlerFunc(s.command)))
	s.mux.Handle("POST /api/approvals/{id}/decision", s.authMutation(http.HandlerFunc(s.approval)))
	s.mux.Handle("GET /api/devices", s.auth(http.HandlerFunc(s.devices)))
	s.mux.Handle("DELETE /api/devices/{id}", s.authMutation(http.HandlerFunc(s.revokeDevice)))
	s.mux.HandleFunc("GET /api/sessions/{id}/events", s.events)
}

type deviceContextKey struct{}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(cookieName)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "pair this device first")
			return
		}
		deviceID, err := s.store.Authenticate(r.Context(), cookie.Value, time.Now())
		if err != nil {
			writeError(w, http.StatusUnauthorized, "pairing is no longer valid")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), deviceContextKey{}, deviceID)))
	})
}

func (s *Server) authMutation(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.validOrigin(r) {
			writeError(w, http.StatusForbidden, "cross-origin request rejected")
			return
		}
		s.auth(next).ServeHTTP(w, r)
	})
}

func deviceFrom(r *http.Request) string {
	value, _ := r.Context().Value(deviceContextKey{}).(string)
	return value
}

func (s *Server) validOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if s.config.PublicURL != "" {
		return strings.TrimRight(origin, "/") == strings.TrimRight(s.config.PublicURL, "/")
	}
	parsed, err := url.Parse(origin)
	return err == nil && parsed.Host == r.Host
}

func randomToken() (string, error) {
	data := make([]byte, 32)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func randomID() string {
	data := make([]byte, 16)
	_, _ = rand.Read(data)
	return base64.RawURLEncoding.EncodeToString(data)
}

func (s *Server) pair(w http.ResponseWriter, r *http.Request) {
	if !s.validOrigin(r) {
		writeError(w, http.StatusForbidden, "cross-origin request rejected")
		return
	}
	var request struct {
		Secret string `json:"secret"`
		Name   string `json:"name"`
	}
	if !decodeBody(w, r, &request) {
		return
	}
	if request.Secret == "" {
		writeError(w, http.StatusBadRequest, "pairing secret is required")
		return
	}
	if request.Name == "" {
		request.Name = "Phone"
	}
	if len(request.Name) > 80 {
		writeError(w, http.StatusBadRequest, "device name is too long")
		return
	}
	now := time.Now()
	if err := s.store.ConsumePairing(r.Context(), request.Secret, now); err != nil {
		writeError(w, http.StatusUnauthorized, "pairing code is invalid or expired")
		return
	}
	token, err := randomToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create credential")
		return
	}
	deviceID := randomID()
	if err := s.store.AddDevice(r.Context(), deviceID, request.Name, token, now); err != nil {
		writeError(w, http.StatusInternalServerError, "could not save device")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: "/", HttpOnly: true, Secure: s.config.Secure,
		SameSite: http.SameSiteStrictMode, MaxAge: 365 * 24 * 60 * 60, Expires: now.AddDate(1, 0, 0),
	})
	writeJSON(w, http.StatusCreated, map[string]any{"deviceId": deviceID, "name": request.Name})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"deviceId": deviceFrom(r)})
}

func (s *Server) providers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manager.Providers(r.Context()))
}

func (s *Server) workspaces(w http.ResponseWriter, r *http.Request) {
	values, err := s.store.Workspaces(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, values)
}

func (s *Server) addWorkspace(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if !decodeBody(w, r, &request) {
		return
	}
	value, err := s.manager.AddWorkspace(r.Context(), request.Name, request.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, value)
}

func (s *Server) sessions(w http.ResponseWriter, r *http.Request) {
	values, err := s.store.Sessions(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, values)
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	var request domain.CreateSessionRequest
	if !decodeBody(w, r, &request) {
		return
	}
	value, err := s.manager.CreateSession(r.Context(), request)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, value)
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	value, err := s.manager.Snapshot(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, value)
}

func (s *Server) resumeSession(w http.ResponseWriter, r *http.Request) {
	value, err := s.manager.ResumeSession(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, value)
}

func (s *Server) changes(w http.ResponseWriter, r *http.Request) {
	value, err := s.manager.Changes(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, value)
}

func (s *Server) control(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Action string `json:"action"`
	}
	if !decodeBody(w, r, &request) {
		return
	}
	id := r.PathValue("id")
	if request.Action == "release" {
		if err := s.manager.ReleaseControl(r.Context(), id, deviceFrom(r), false); err != nil {
			writeAppError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"released": true})
		return
	}
	if request.Action != "acquire" && request.Action != "renew" {
		writeError(w, http.StatusBadRequest, "action must be acquire, renew, or release")
		return
	}
	session, err := s.manager.AcquireControl(r.Context(), id, deviceFrom(r), false)
	if err != nil {
		writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, session)
}

func (s *Server) command(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID      string          `json:"id"`
		Kind    string          `json:"kind"`
		Payload json.RawMessage `json:"payload"`
	}
	if !decodeBody(w, r, &request) {
		return
	}
	command, err := s.manager.Send(r.Context(), app.SendRequest{
		SessionID: r.PathValue("id"), DeviceID: deviceFrom(r), CommandID: request.ID,
		Kind: request.Kind, Payload: request.Payload,
	})
	if err != nil {
		writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, command)
}

func (s *Server) approval(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Decision string `json:"decision"`
	}
	if !decodeBody(w, r, &request) {
		return
	}
	if request.Decision != "approve" && request.Decision != "deny" {
		writeError(w, http.StatusBadRequest, "decision must be approve or deny")
		return
	}
	if err := s.manager.DecideApproval(r.Context(), r.PathValue("id"), deviceFrom(r), false, request.Decision == "approve"); err != nil {
		writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"decided": true})
}

func (s *Server) devices(w http.ResponseWriter, r *http.Request) {
	values, err := s.store.Devices(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, values)
}

func (s *Server) revokeDevice(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("id")
	if err := s.manager.RevokeDevice(r.Context(), deviceID); err != nil {
		writeAppError(w, err)
		return
	}
	s.DisconnectDevice(deviceID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "pair this device first")
		return
	}
	deviceID, err := s.store.Authenticate(r.Context(), cookie.Value, time.Now())
	if err != nil {
		writeError(w, http.StatusUnauthorized, "pairing is no longer valid")
		return
	}
	if !s.validOrigin(r) {
		writeError(w, http.StatusForbidden, "cross-origin request rejected")
		return
	}
	sessionID := r.PathValue("id")
	_, err = s.manager.Snapshot(r.Context(), sessionID)
	if err != nil {
		writeAppError(w, err)
		return
	}
	conn, err := s.upgrade.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	s.sockets.add(deviceID, conn)
	defer s.sockets.remove(deviceID, conn)
	stream, unsubscribe := s.manager.Hub().Subscribe(sessionID, 128)
	defer unsubscribe()
	snapshot, err := s.manager.Snapshot(r.Context(), sessionID)
	if err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	})
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	_ = writeWebSocket(conn, map[string]any{"type": "snapshot", "data": snapshot})
	for _, event := range snapshot.Events {
		if err := writeWebSocket(conn, map[string]any{"type": "event", "data": event}); err != nil {
			return
		}
	}
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	last := snapshot.Session.Sequence
	if len(snapshot.Events) > 0 {
		last = snapshot.Events[len(snapshot.Events)-1].Sequence
	}
	for {
		select {
		case event, ok := <-stream:
			if !ok {
				return
			}
			if event.Sequence <= last {
				continue
			}
			last = event.Sequence
			if err := writeWebSocket(conn, map[string]any{"type": "event", "data": event}); err != nil {
				return
			}
		case <-ping.C:
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		case <-readDone:
			return
		}
	}
}

func writeWebSocket(conn *websocket.Conn, value any) error {
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return conn.WriteJSON(value)
}

func decodeBody(w http.ResponseWriter, r *http.Request, target any) bool {
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request")
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "request must contain one JSON value")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": message})
}

func writeAppError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, app.ErrNoControl):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, app.ErrBusy):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, app.ErrBadRequest):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		log.Printf("request error: %v", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func Serve(listener net.Listener, handler http.Handler) *http.Server {
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		IdleTimeout: 90 * time.Second,
	}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("server: %v", err)
		}
	}()
	return server
}

func CleanPath(value string) string {
	return path.Clean("/" + value)
}
