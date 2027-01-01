package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/notifications"
)

type notificationAdmin interface {
	List(context.Context, uuid.UUID, notifications.Filter) (notifications.Page, error)
	Act(context.Context, uuid.UUID, uuid.UUID, int64, string, uuid.UUID) error
	ReadAll(context.Context, uuid.UUID, int64) error
	Rules(context.Context) (notifications.Rules, error)
	Save(context.Context, notifications.Rules) (notifications.Rules, error)
}

func (s *Server) SetNotifications(admin notificationAdmin) { s.notifications = admin }

func (s *Server) notificationActor(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	client, ok := auth.ClientFromContext(r.Context())
	if s.notifications == nil || !ok || client.ID == uuid.Nil {
		writeError(w, http.StatusNotFound, errcode.NotFound, "notifications unavailable")
		return uuid.Nil, false
	}
	return client.ID, true
}

func notificationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, notifications.ErrInvalid):
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "invalid notification request")
	case errors.Is(err, notifications.ErrChanged):
		writeError(w, http.StatusConflict, errcode.InvalidRequest, "notification or rules changed")
	default:
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "notifications unavailable")
	}
}

func notificationNumber(raw string) (int64, bool) {
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil && n > 0 && strconv.FormatInt(n, 10) == raw
}

func notificationFilter(raw string) (notifications.Filter, bool) {
	f := notifications.Filter{Limit: 25}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return f, false
	}
	for key, values := range q {
		if len(values) != 1 {
			return f, false
		}
		v := values[0]
		switch key {
		case "state":
			if v != "unread" && v != "active" && v != "closed" {
				return f, false
			}
			f.State = v
		case "source":
			if v != "workers" && v != "queue" && v != "monitoring" && v != "storage" {
				return f, false
			}
			f.Source = v
		case "limit":
			f.Limit, err = strconv.Atoi(v)
			if err != nil || f.Limit < 1 || f.Limit > 50 {
				return f, false
			}
		case "cursor":
			n, ok := notificationNumber(v)
			if !ok {
				return f, false
			}
			f.Before = n
		default:
			return f, false
		}
	}
	return f, true
}

func (s *Server) handleNotifications(w http.ResponseWriter, r *http.Request) {
	id, ok := s.notificationActor(w, r)
	if !ok {
		return
	}
	f, ok := notificationFilter(r.URL.RawQuery)
	if !ok {
		notificationError(w, notifications.ErrInvalid)
		return
	}
	page, err := s.notifications.List(r.Context(), id, f)
	if err != nil {
		notificationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleNotificationRules(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.notificationActor(w, r); !ok {
		return
	}
	rules, err := s.notifications.Rules(r.Context())
	if err != nil {
		notificationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rules)
}

func (s *Server) handleSaveNotificationRules(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.notificationActor(w, r); !ok {
		return
	}
	// A JSON null must not silently disable a rule.
	rules := notifications.Rules{Offline: -1, Queue: -1, Errors: -1, CPU: -1, Certificate: -1, Storage: -1}
	if !clientField(w, r, map[string]any{"revision": &rules.Revision, "offline_minutes": &rules.Offline,
		"queue_minutes": &rules.Queue, "error_percent": &rules.Errors, "cpu_percent": &rules.CPU,
		"certificate_days": &rules.Certificate, "storage_minutes": &rules.Storage}) {
		return
	}
	updated, err := s.notifications.Save(r.Context(), rules)
	if err != nil {
		notificationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleReadAll(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.notificationActor(w, r)
	if !ok {
		return
	}
	var raw string
	if !clientField(w, r, map[string]any{"through": &raw}) {
		return
	}
	through, ok := notificationNumber(raw)
	if !ok {
		notificationError(w, notifications.ErrInvalid)
		return
	}
	if err := s.notifications.ReadAll(r.Context(), actor, through); err != nil {
		notificationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleNotificationAction(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.notificationActor(w, r)
	if !ok {
		return
	}
	var raw, action string
	var assignment uuid.UUID
	if !clientField(w, r, map[string]any{"version": &raw, "action": &action, "assignment": &assignment}) {
		return
	}
	version, ok := notificationNumber(raw)
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if !ok || err != nil || id == uuid.Nil || assignment == uuid.Nil {
		notificationError(w, notifications.ErrInvalid)
		return
	}
	if err := s.notifications.Act(r.Context(), actor, id, version, action, assignment); err != nil {
		notificationError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
