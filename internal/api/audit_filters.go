package api

import (
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/audit"
)

func auditFilters(raw string) (audit.Filter, bool) {
	q, err := url.ParseQuery(raw)
	f := audit.Filter{Limit: 20}
	if err != nil {
		return f, false
	}
	for key, values := range q {
		if len(values) != 1 {
			return f, false
		}
		value := values[0]
		switch key {
		case "include":
			if value != "notifications" {
				return f, false
			}
			f.IncludeNotifications = true
		case "category":
			switch value {
			case "client", "key", "limits", "worker", "preset", "workflow", "job", "storage", "settings", "notifications":
				f.Category = value
			default:
				return f, false
			}
		case "source":
			if value != "api" && value != "cli" {
				return f, false
			}
			f.Source = value
		case "actor_id", "target_id":
			id, err := uuid.Parse(value)
			if err != nil || id == uuid.Nil {
				return f, false
			}
			if key == "actor_id" {
				f.Actor = &id
			} else {
				f.Target = &id
			}
		case "q":
			if len(value) > 256 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
				return f, false
			}
			f.Query = strings.TrimSpace(value)
		case "limit":
			f.Limit, err = strconv.Atoi(value)
			if err != nil || f.Limit < 1 || f.Limit > 100 {
				return f, false
			}
		case "cursor":
			f.Before, err = strconv.ParseInt(value, 10, 64)
			if err != nil || f.Before < 1 || strconv.FormatInt(f.Before, 10) != value {
				return f, false
			}
		case "period":
			switch value {
			case "today":
				f.Days = 1
			case "7d":
				f.Days = 7
			case "30d":
				f.Days = 30
			default:
				return f, false
			}
		default:
			return f, false
		}
	}
	return f, true
}
