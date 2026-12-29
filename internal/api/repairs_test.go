package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

type fakeRepairs struct {
	err     error
	applied []string
}

func (f *fakeRepairs) Status(context.Context) repair.Status {
	return repair.Status{Mode: repair.ModeDryRun, Problems: []repair.Problem{}}
}
func (f *fakeRepairs) Apply(_ context.Context, id, _ string) error {
	f.applied = append(f.applied, id)
	return f.err
}

func TestRepairsAPI(t *testing.T) {
	const apply = "/api/repairs/abc/apply"
	tests := []struct {
		name, method, path, groups string
		err                        error
		code                       int
		body                       string
	}{
		{"status", "GET", "/api/repairs", "superadmin", nil, 200, `"generalFailure":null,"problems":[]`},
		{"status for a member", "GET", "/api/repairs", "portal", nil, 403, "forbidden"},
		{"accepted", "POST", apply, "superadmin", nil, 202, "abc"},
		{"no answer yet", "POST", apply, "superadmin", repair.ErrNoAnswer, 202, "abc"},
		{"apply by a member", "POST", apply, "portal", nil, 403, "forbidden"},
		{"apply by GET", "GET", apply, "superadmin", nil, 405, "method_not_allowed"},
		{"expired", "POST", apply, "superadmin", repair.ErrExpired, 409, `"expired"`},
		{"twice", "POST", apply, "superadmin", repair.ErrAlreadyApplied, 409, "already_applied"},
		{"off", "POST", apply, "superadmin", repair.ErrOff, 409, "repairs_off"},
		{"alert only", "POST", apply, "superadmin", repair.ErrAlertOnly, 409, "alert_only"},
		{"busy", "POST", apply, "superadmin", repair.ErrBusy, 409, "busy"},
		{"old agent", "POST", apply, "superadmin", &repair.UnavailableError{Reason: repair.UnavailableTooOld}, 409, "agent_too_old"},
		{"failure without detail", "POST", apply, "superadmin", errors.New("secret detail"), 502, "repair_failed"},
		{"other path", "POST", "/api/repairs/abc", "superadmin", nil, 404, "not_found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := &fakeRepairs{err: tt.err}
			h := NewHandler(watch.NewStore(), repair.NewHistory(10), fakeLinks{}, "X-Groups").WithRepairs(svc)
			req := httptest.NewRequest(tt.method, tt.path, nil)
			req.Header.Set("X-Groups", tt.groups)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tt.code || !strings.Contains(w.Body.String(), tt.body) || strings.Contains(w.Body.String(), "secret") {
				t.Errorf("%d %s", w.Code, w.Body.String())
			}
			if (len(svc.applied) == 1) != (tt.code == http.StatusAccepted || tt.err != nil) {
				t.Errorf("applied = %v", svc.applied)
			}
		})
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/repairs", nil)
	req.Header.Set("X-Groups", "superadmin")
	NewHandler(watch.NewStore(), repair.NewHistory(10), fakeLinks{}, "X-Groups").ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("without the service: %d", w.Code)
	}
}
