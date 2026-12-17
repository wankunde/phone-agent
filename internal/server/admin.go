package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"phone-agent/internal/app"
	"phone-agent/internal/domain"
	"phone-agent/internal/store"
)

type Admin struct {
	store      *store.Store
	manager    *app.Manager
	publicURL  string
	mux        *http.ServeMux
	disconnect func(string)
}

func NewAdmin(st *store.Store, manager *app.Manager, publicURL string, disconnect func(string)) *Admin {
	admin := &Admin{
		store: st, manager: manager, publicURL: strings.TrimRight(publicURL, "/"),
		mux: http.NewServeMux(), disconnect: disconnect,
	}
	admin.mux.HandleFunc("POST /pair", admin.pair)
	admin.mux.HandleFunc("GET /devices", admin.devices)
	admin.mux.HandleFunc("POST /devices/{id}/revoke", admin.revoke)
	admin.mux.HandleFunc("POST /sessions/{id}/control", admin.control)
	return admin
}

func (a *Admin) Handler() http.Handler { return a.mux }

func (a *Admin) pair(w http.ResponseWriter, r *http.Request) {
	if a.publicURL == "" {
		writeError(w, http.StatusBadRequest, "start the daemon with --public-url before pairing")
		return
	}
	var request struct {
		Name string `json:"name"`
	}
	if !decodeBody(w, r, &request) {
		return
	}
	if request.Name == "" {
		request.Name = "Phone"
	}
	secret, err := randomToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not generate pairing code")
		return
	}
	expires := time.Now().Add(10 * time.Minute)
	if err := a.store.AddPairing(r.Context(), secret, expires); err != nil {
		writeError(w, http.StatusInternalServerError, "could not save pairing code")
		return
	}
	writeJSON(w, http.StatusCreated, domain.PairingResult{
		URL: a.publicURL + "/#pair=" + secret, ExpiresAt: expires,
	})
}

func (a *Admin) devices(w http.ResponseWriter, r *http.Request) {
	values, err := a.store.Devices(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, values)
}

func (a *Admin) revoke(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("id")
	if err := a.manager.RevokeDevice(r.Context(), deviceID); err != nil {
		writeAppError(w, err)
		return
	}
	if a.disconnect != nil {
		a.disconnect(deviceID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Admin) control(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Action string `json:"action"`
	}
	if !decodeBody(w, r, &request) {
		return
	}
	id := r.PathValue("id")
	if request.Action == "release" {
		if err := a.manager.ReleaseControl(r.Context(), id, "", true); err != nil {
			writeAppError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if request.Action != "reclaim" {
		writeError(w, http.StatusBadRequest, "action must be reclaim or release")
		return
	}
	session, err := a.manager.AcquireControl(r.Context(), id, "", true)
	if err != nil {
		writeAppError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, session)
}

func DecodeAdminError(data []byte) string {
	var response struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &response) == nil && response.Error != "" {
		return response.Error
	}
	return "administrative request failed"
}
