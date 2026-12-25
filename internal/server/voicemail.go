package server

import (
	"crypto/subtle"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Battery233/sim-harbor/internal/config"
	"github.com/Battery233/sim-harbor/internal/recording"
	"github.com/Battery233/sim-harbor/internal/store"
)

const maxVoicemailBytes = recording.MaxBytes

var voicemailTokenPattern = regexp.MustCompile(`^[0-9a-f]{32,64}$`)

func voicemailUploadPath(path string) bool {
	const prefix = "/api/voicemail/amr/"
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	token := strings.TrimPrefix(path, prefix)
	return !strings.Contains(token, "/") && voicemailTokenPattern.MatchString(token)
}

// UploadHandler has no management mux, static file handler or redirects.
func (s *Server) UploadHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.traffic.requests.Add(1)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodPost || !voicemailUploadPath(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		s.serveUpload(w, r)
	})
}

func (s *Server) serveUpload(w http.ResponseWriter, r *http.Request) {
	s.traffic.uploads.Add(1)
	if r.URL.RawPath != "" || len(r.URL.RawQuery) > 2048 {
		http.NotFound(w, r)
		return
	}
	if !sameOrigin(r) {
		reply(w, 403, map[string]string{"error": "origin_rejected"})
		return
	}
	s.receiveVoicemail(w, r)
}

func (s *Server) receiveVoicemail(w http.ResponseWriter, r *http.Request) {
	if !s.Config.VoicemailEnabled {
		s.recordVoicemailRejection("reception_disabled")
		reply(w, 404, map[string]string{"error": "not_found"})
		return
	}
	if !s.voicemailSourceOK(r) {
		s.recordVoicemailRejection("source_rejected")
		reply(w, 403, map[string]string{"error": "voicemail_source_rejected"})
		return
	}
	public := s.Config.VoicemailMode() == "public"
	if public {
		if !s.voicemailIngress.admit(time.Now()) {
			s.recordVoicemailRejection("upload_busy")
			w.Header().Set("Retry-After", "1")
			reply(w, 429, map[string]string{"error": "voicemail_upload_busy"})
			return
		}
		defer s.voicemailIngress.release()
	}
	expected, ok := config.VoicemailUploadToken(s.Config.VoicemailAMRURL, s.Config.VoicemailMode())
	got := strings.TrimPrefix(r.URL.Path, "/api/voicemail/amr/")
	if !ok || len(got) != len(expected) || subtle.ConstantTimeCompare([]byte(got), []byte(expected)) != 1 {
		s.recordVoicemailRejection("token_rejected")
		reply(w, 401, map[string]string{"error": "voicemail_upload_rejected"})
		return
	}
	slot, start, phone, problem := voicemailQuery(r)
	if problem != "" {
		s.recordVoicemailRejection("media_rejected")
		reply(w, 400, map[string]string{"error": problem})
		return
	}
	// Older LAN boards may omit slot. Public uploads must identify a selected slot.
	if (slot != 0 || public) && !slices.Contains(s.Config.VoicemailSlots, slot) {
		s.recordVoicemailRejection("slot_rejected")
		reply(w, 403, map[string]string{"error": "voicemail_slot_rejected"})
		return
	}
	audio, problem := readVoicemailUpload(w, r)
	if problem != "" {
		s.recordVoicemailRejection("media_rejected")
		reply(w, 400, map[string]string{"error": problem})
		return
	}
	limit := int64(0)
	if public {
		limit = s.Config.VoicemailStorageLimit()
	}
	s.notificationGate.Lock()
	defer s.notificationGate.Unlock()
	mediaID, createdAt, duplicate, err := s.Store.SaveVoicemail(r.Context(), s.Config.DataDir, audio, slot, phone, start, time.Now().Unix(), limit)
	if errors.Is(err, store.ErrVoicemailCapacity) {
		reason := "bytes"
		var capacity *store.VoicemailCapacityError
		if errors.As(err, &capacity) {
			reason = capacity.Reason
		}
		s.recordVoicemailRejection("capacity_" + reason)
		reply(w, 507, map[string]string{"error": "voicemail_storage_full", "reason": reason})
		return
	}
	if err != nil || mediaID == "" {
		s.recordVoicemailRejection("store_failed")
		reply(w, 503, map[string]string{"error": "database_unavailable"})
		return
	}
	s.recordRecordingStored(r.Context(), mediaID, slot, duplicate)
	reply(w, 200, map[string]any{"errcode": 0, "errmsg": "success", "type": "amr", "media_id": mediaID, "created_at": createdAt})
}

func (s *Server) voicemailSourceOK(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if s.Config.VoicemailMode() == "public" {
		return s.Config.AllowsVoicemailProxy(ip)
	}
	if !s.Config.AllowlistEnabled() {
		return false
	}
	return s.Config.Allows(&net.TCPAddr{IP: ip, Port: 1})
}

func readVoicemailUpload(w http.ResponseWriter, r *http.Request) ([]byte, string) {
	const maxRequest = maxVoicemailBytes + 64*1024
	const rejected = "voicemail_media_rejected"
	if r.ContentLength > maxRequest {
		return nil, rejected
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequest)
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err == nil && strings.HasPrefix(media, "multipart/") {
		reader, err := r.MultipartReader()
		if err != nil {
			return nil, rejected
		}
		audio, problem := firstAMRPart(reader)
		if problem != "" {
			return nil, problem
		}
		// Include trailing fields and chunked bodies in the total request budget.
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return nil, rejected
		}
		return audio, ""
	}
	audio, err := io.ReadAll(io.LimitReader(r.Body, maxVoicemailBytes+1))
	if err != nil || !recording.ValidUpload(audio) {
		return nil, rejected
	}
	return audio, ""
}

func voicemailQuery(r *http.Request) (int, int64, string, string) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query["slot"]) > 1 || len(query["phone"]) > 1 || len(query["start"]) > 1 {
		return 0, 0, "", "voicemail_media_rejected"
	}
	slotText := query.Get("slot")
	slot := 0
	if slotText != "" {
		n, err := strconv.Atoi(slotText)
		if err != nil || (n != 1 && n != 2) {
			return 0, 0, "", "voicemail_media_rejected"
		}
		slot = n
	}
	startText := query.Get("start")
	var start int64
	if startText != "" {
		n, err := strconv.ParseInt(startText, 10, 64)
		if err != nil || n < 0 || n > 9999999999 {
			return slot, 0, "", "voicemail_media_rejected"
		}
		start = n
	}
	phone := strings.TrimSpace(query.Get("phone"))
	if len(phone) > 128 || strings.ContainsAny(phone, "\x00\r\n") {
		return slot, start, "", "voicemail_media_rejected"
	}
	return slot, start, phone, ""
}

func firstAMRPart(reader *multipart.Reader) ([]byte, string) {
	var fallback, media []byte
	for count := 0; ; count++ {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil || count >= 16 {
			return nil, "voicemail_media_rejected"
		}
		if media != nil {
			if _, err := io.Copy(io.Discard, part); err != nil {
				return nil, "voicemail_media_rejected"
			}
			continue
		}
		data, err := io.ReadAll(io.LimitReader(part, maxVoicemailBytes+1))
		part.Close()
		if err != nil || len(data) > maxVoicemailBytes {
			return nil, "voicemail_media_rejected"
		}
		if !recording.ValidUpload(data) {
			continue
		}
		if part.FormName() == "media" {
			media = data
		} else if fallback == nil {
			fallback = data
		}
	}
	if media != nil {
		return media, ""
	}
	if fallback == nil {
		return nil, "voicemail_media_rejected"
	}
	return fallback, ""
}
