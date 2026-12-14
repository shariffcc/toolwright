package share

import (
	"context"
	"crypto/subtle"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"
)

// cookieName holds the session secret once the PIN was entered.
const cookieName = "tw_share"

// Handler routes requests. Only /<token>/ and /<token>/pin exist; any
// other path, including a wrong token, is a plain 404, so a scanner cannot
// tell a share from nothing.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	// Serve waits for running handlers before it returns.
	s.mu.Lock()
	s.active++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}()
	// At expiry or Ctrl-C the request's context ends. A handler blocked
	// reading an upload or writing a download would not notice, so the
	// connection's deadlines are moved to now: the blocked call returns
	// with an error, the handler cleans up and returns, and Serve's
	// Shutdown does not have to wait for it.
	rc := http.NewResponseController(w)
	stopWatch := context.AfterFunc(r.Context(), func() {
		now := time.Now()
		_ = rc.SetReadDeadline(now)
		_ = rc.SetWriteDeadline(now)
	})
	defer stopWatch()
	rest, ok := strings.CutPrefix(r.URL.Path, "/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	tok, sub, hasSlash := strings.Cut(rest, "/")
	// ConstantTimeCompare takes as long for a wrong first character as for
	// a wrong last one, so timing does not leak the token bit by bit.
	if subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) != 1 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer") // the URL is the secret
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch {
	case !hasSlash:
		http.Redirect(w, r, "/"+s.token+"/", http.StatusMovedPermanently)
	case sub == "pin" && s.pin != "":
		s.handlePIN(w, r)
	case sub != "":
		http.NotFound(w, r)
	case s.isFinished():
		http.Error(w, "this share has ended", http.StatusGone)
	case !s.authorized(r):
		s.pinPage(w, http.StatusOK, "")
	case s.opts.Receive:
		s.handleReceive(w, r)
	default:
		s.handleSend(w, r)
	}
}

func (s *Server) isFinished() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finished
}

// authorized reports whether the request may see the share: always
// without a PIN, otherwise with the session cookie set after the PIN.
func (s *Server) authorized(r *http.Request) bool {
	if s.pin == "" {
		return true
	}
	c, err := r.Cookie(cookieName)
	return err == nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.session)) == 1
}

// handlePIN checks a PIN. After MaxPINFailures wrong ones the share stops:
// with the token known, 10^6 PINs would otherwise be a short brute force.
func (s *Server) handlePIN(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Redirect(w, r, "/"+s.token+"/", http.StatusSeeOther)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	// Check and count under one lock, so concurrent guesses cannot all
	// pass the "not locked yet" test before any of them is counted.
	guess := []byte(strings.TrimSpace(r.PostFormValue("pin")))
	s.mu.Lock()
	locked := s.failures >= s.opts.MaxPINFailures
	ok := !locked && subtle.ConstantTimeCompare(guess, []byte(s.pin)) == 1
	if !locked && !ok {
		s.failures++
	}
	failures := s.failures
	s.mu.Unlock()
	if locked {
		http.Error(w, "too many wrong PINs: this share is stopped", http.StatusForbidden)
		return
	}
	if !ok {
		s.event(Event{Kind: EventPINFailed, Remote: r.RemoteAddr})
		if failures >= s.opts.MaxPINFailures {
			s.requestStop(ReasonLocked)
			http.Error(w, "too many wrong PINs: this share is stopped", http.StatusForbidden)
			return
		}
		s.pinPage(w, http.StatusUnauthorized, fmt.Sprintf("Wrong PIN (%d tries left).", s.opts.MaxPINFailures-failures))
		return
	}
	// Not Secure: tw share is plain HTTP on the LAN (documented), and a
	// Secure cookie would never be sent back over http, breaking the PIN.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: see above
		Name: cookieName, Value: s.session, Path: "/" + s.token + "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, "/"+s.token+"/", http.StatusSeeOther)
}

// Pages are tiny and self-contained (no external CSS or scripts).
var pages = template.Must(template.New("pin").Parse(`<!doctype html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>tw share</title><style>body{font:16px sans-serif;margin:2em auto;max-width:28em;padding:0 1em}
input,button{font-size:1.2em;padding:.3em}</style></head><body>
<h1>tw share</h1>
{{if .Message}}<p><strong>{{.Message}}</strong></p>{{end}}
<form method="post" action="/{{.Token}}/pin">
<label>PIN <input name="pin" inputmode="numeric" autocomplete="off" maxlength="6" autofocus></label>
<button type="submit">Open</button></form></body></html>
`))

var uploadPage = template.Must(template.New("upload").Parse(`<!doctype html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>tw share: send files</title><style>body{font:16px sans-serif;margin:2em auto;max-width:28em;padding:0 1em}
input,button{font-size:1.1em;padding:.3em;margin:.3em 0}</style></head><body>
<h1>Send files</h1>
{{if .Message}}<p><strong>{{.Message}}</strong></p>{{end}}
<form method="post" action="/{{.Token}}/" enctype="multipart/form-data">
<input type="file" name="file" multiple required><br>
<button type="submit">Upload</button></form>
<p>At most {{.Max}}.</p></body></html>
`))

type pageData struct {
	Token   string
	Message string
	Max     string
}

func (s *Server) pinPage(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = pages.Execute(w, pageData{Token: s.token, Message: msg})
}
