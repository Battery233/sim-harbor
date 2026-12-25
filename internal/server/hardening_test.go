package server

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Battery233/sim-harbor/internal/config"
)

func TestSplitHTTPAndSelectedSlot(t *testing.T) {
	s, _ := fixture(t, 1, func(c *config.Config) {
		publicRecording(c)
		c.SkipAdminToken = true
		c.VoicemailSlots = []int{1}
		c.PublicURL = "https://panel.example.com"
	})
	upload, management, shared := s.UploadHandler(), s.ManagementHandler(), s.Handler()
	path := "/api/voicemail/amr/" + strings.Repeat("ab", 16)
	send := func(h http.Handler, method, path string) int {
		t.Helper()
		r := httptest.NewRequest(method, "https://upload.example.com"+path, strings.NewReader("#!AMR\n\x04SYNTHETIC-NB"))
		r.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for _, p := range []string{"/", "/api/auth", "/api/settings", "/api/health", "/api/messages", "/api/backups", "/assets/app.js", path} {
		for _, h := range []http.Handler{shared, upload} {
			if status := send(h, "GET", p); status != 404 {
				t.Fatal(p, status)
			}
		}
	}
	if send(management, "POST", path+"?slot=1") != 404 || send(upload, "POST", "/api/settings/restart") != 404 {
		t.Fatal("request reached wrong listener")
	}
	for suffix, want := range map[string]int{"": 403, "?slot=2": 403, "?slot=1&slot=2": 400, "?slot=3": 400, "?slot=1&phone=%ZZ": 400} {
		if got := send(upload, "POST", path+suffix); got != want {
			t.Fatal(suffix, got)
		}
	}
	var count int
	if err := s.Store.DB.QueryRow("SELECT count(*) FROM voicemails").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if got := send(upload, "POST", path+"?slot=1"); got != 200 {
		t.Fatal(got)
	}
	if got := send(shared, "POST", path+"?slot=1"); got != 200 {
		t.Fatal(got)
	}
	if got := request(s, "GET", "https://panel.example.com/api/state", "", ""); got.Code != 200 {
		t.Fatal(got.Code)
	}
	s.Config.VoicemailEnabled = false
	if got := send(upload, "POST", path+"?slot=1"); got != 404 {
		t.Fatal(got)
	}
}

func TestUploadBoundsIncludeMultipartTail(t *testing.T) {
	for _, tc := range []struct {
		fields, tail int
		valid        bool
	}{{15, 2, true}, {16, 2, false}, {1, maxVoicemailBytes + 65536, false}} {
		var buf bytes.Buffer
		writer := multipart.NewWriter(&buf)
		if err := writer.WriteField("media", "#!AMR\n\x04SYNTHETIC-NB"); err != nil {
			t.Fatal(err)
		}
		for range tc.fields {
			if err := writer.WriteField("extra", strings.Repeat("x", tc.tail)); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/", &buf)
		r.ContentLength = -1
		r.Header.Set("Content-Type", writer.FormDataContentType())
		_, problem := readVoicemailUpload(httptest.NewRecorder(), r)
		if (problem == "") != tc.valid {
			t.Fatal(tc, problem)
		}
	}
}

func TestResourceAlertsAndConnectionBudget(t *testing.T) {
	var pushes atomic.Int32
	s := capacityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if strings.Contains(payload["body"], "SYNTHETIC") || !strings.Contains(payload["body"], "CPU") {
			t.Error("unexpected resource message")
		}
		pushes.Add(1)
		io.WriteString(w, "{\"code\":200}")
	})
	state := s.ConnectionLimit(1)
	first, peer := net.Pipe()
	defer first.Close()
	defer peer.Close()
	state(first, http.StateNew)
	for range 5 {
		other, remote := net.Pipe()
		state(other, http.StateNew)
		remote.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := remote.Read(make([]byte, 1)); err != io.EOF {
			t.Fatal(err)
		}
		state(other, http.StateClosed)
		remote.Close()
	}
	state(first, http.StateClosed)
	m := resourceMonitor{next: map[string]time.Time{}}
	if first := m.observe(&s.traffic, 0.4, 1<<30, nil); len(first) != 1 || first["http"] == "" {
		t.Fatal(first)
	}
	s.traffic.requests.Add(1200)
	s.traffic.rejections.Add(10)
	s.traffic.tcpInvalid.Add(30)
	issues := m.observe(&s.traffic, 0.41, 512<<20, nil)
	if len(issues) != 5 {
		t.Fatal(issues)
	}
	if normal := m.observe(&s.traffic, 0, 1<<30, nil); len(normal) != 0 {
		t.Fatal(normal)
	}
	now := time.Now()
	s.reportResources(t.Context(), &m, now, issues)
	if pushes.Load() != 0 {
		t.Fatal("disabled alerts sent")
	}
	s.Config.StatusAlertsEnabled = nil
	m.next = map[string]time.Time{}
	s.reportResources(t.Context(), &m, now, issues)
	s.reportResources(t.Context(), &m, now.Add(29*time.Minute), issues)
	if pushes.Load() != 1 {
		t.Fatal("cooldown or coalescing failed")
	}
	s.reportResources(t.Context(), &m, now.Add(30*time.Minute), issues)
	if pushes.Load() != 2 {
		t.Fatal("persistent issue did not notify again")
	}
	if _, err := s.Store.DB.Exec("INSERT INTO recovery_guard(id,restored_at,archive_sha256) VALUES(1,1,'synthetic')"); err != nil {
		t.Fatal(err)
	}
	s.reportResources(t.Context(), &m, now.Add(time.Hour), issues)
	if pushes.Load() != 2 {
		t.Fatal("restore guard ignored")
	}
}
