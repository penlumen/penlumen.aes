package web

import (
	"net"
	"net/http"
	"strings"
)

// Exams' own https:// certificate (package tlscert): student computers
// install its authority once, from /certificate, so the camera, microphone
// and screen can be shared in monitored exams.

func (s *Server) certificatePage(w http.ResponseWriter, r *http.Request) {
	if s.caCert == nil {
		s.fail(w, r, http.StatusNotFound, "Exams isn't serving https:// on this computer (AES_HTTPS_ADDR is off).")
		return
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	s.render(w, r, http.StatusOK, "certificate.html", map[string]any{
		"SecureURL": "https://" + net.JoinHostPort(strings.Trim(host, "[]"), s.httpsPort),
	})
}

func (s *Server) certificateFile(w http.ResponseWriter, r *http.Request) {
	if s.caCert == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="exams-ca.crt"`)
	w.Write(s.caCert)
}

// ToHTTPS sends people who open Exams by its network address over http://
// to its https:// address, where the camera and screen can be shared. This
// computer (localhost), the certificate page, webhooks and anything behind
// a proxy stay as they are.
func (s *Server) ToHTTPS(next http.Handler) http.Handler {
	if s.httpsPort == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		host = strings.Trim(host, "[]")
		ip := net.ParseIP(host)
		local := host == "localhost" || (ip != nil && ip.IsLoopback())
		stay := r.TLS != nil || local || host == "" ||
			(r.Method != http.MethodGet && r.Method != http.MethodHead) ||
			r.Header.Get("X-Forwarded-Proto") != "" || r.Header.Get("X-Forwarded-Host") != "" ||
			strings.HasPrefix(r.URL.Path, "/certificate") || strings.HasPrefix(r.URL.Path, "/webhooks/") ||
			r.URL.Path == "/healthz"
		if stay {
			next.ServeHTTP(w, r)
			return
		}
		http.Redirect(w, r, "https://"+net.JoinHostPort(host, s.httpsPort)+r.URL.RequestURI(), http.StatusFound)
	})
}
