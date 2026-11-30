package handler

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func cookieValue(jar http.CookieJar, u *url.URL, name string) string {
	for _, c := range jar.Cookies(u) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

func dropCookie(jar http.CookieJar, u *url.URL, name string) {
	jar.SetCookies(u, []*http.Cookie{{Name: name, Value: "", Path: "/", MaxAge: -1}})
}

// The refresh token must be single-use: using it rotates it, and replaying the
// spent value must not open a session.
func TestRefreshTokenRotation(t *testing.T) {
	e := setup(t)
	c := newHTTPClient()
	e.login(t, c, "admin@test.local", "Admin123!")

	base, err := url.Parse(e.srv.URL)
	if err != nil {
		t.Fatalf("parse base url: %v", err)
	}
	first := cookieValue(c.Jar, base, refreshCookie)
	if first == "" {
		t.Fatal("login did not set a refresh cookie")
	}

	// Simulate an expired access token so the next request has to refresh.
	dropCookie(c.Jar, base, accessCookie)
	resp := e.get(t, c, "/admin")
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("request with refresh only = %d, want 200", resp.StatusCode)
	}

	second := cookieValue(c.Jar, base, refreshCookie)
	if second == "" {
		t.Fatal("refresh did not issue a new refresh cookie")
	}
	if second == first {
		t.Fatal("refresh token was reused instead of rotated")
	}

	// Replaying the spent token must be rejected.
	replay, err := http.NewRequest(http.MethodGet, e.srv.URL+"/admin", nil)
	if err != nil {
		t.Fatalf("build replay: %v", err)
	}
	replay.AddCookie(&http.Cookie{Name: refreshCookie, Value: first})
	plain := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	reply, err := plain.Do(replay)
	if err != nil {
		t.Fatalf("replay request: %v", err)
	}
	io.Copy(io.Discard, reply.Body)
	reply.Body.Close()
	if reply.StatusCode != http.StatusSeeOther || reply.Header.Get("Location") != "/login" {
		t.Fatalf("spent refresh token = %d %q, want 303 /login", reply.StatusCode, reply.Header.Get("Location"))
	}
}

// Changing the password must kill the sessions that were already open: the old
// access token is retired through users.updated_at and the refresh token revoked.
func TestPasswordChangeInvalidatesOpenSessions(t *testing.T) {
	e := setup(t)
	c := newHTTPClient()
	e.login(t, c, "cliente@demo.local", "Cliente123!")

	// The check compares second-precision timestamps, so cross a boundary.
	time.Sleep(1100 * time.Millisecond)

	token := e.csrf(t, c)
	form := url.Values{}
	form.Set("current_password", "Cliente123!")
	form.Set("password", "NuevaClave123!")
	form.Set("confirm", "NuevaClave123!")
	resp := e.post(t, c, "/change-password", token, form)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("change password = %d, want 303", resp.StatusCode)
	}

	for _, path := range []string{"/admin", "/client"} {
		resp = e.get(t, c, path)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("%s after password change = %d, want a redirect to /login", path, resp.StatusCode)
		}
	}
}

// Requesting a reset twice must leave only the newest link valid.
func TestForgotPasswordKeepsOnlyTheNewestToken(t *testing.T) {
	e := setup(t)
	c := newHTTPClient()
	token := e.csrf(t, c)

	for i := 0; i < 2; i++ {
		form := url.Values{}
		form.Set("csrf_token", token)
		form.Set("email", "cliente@demo.local")
		resp, err := c.PostForm(e.srv.URL+"/forgot-password", form)
		if err != nil {
			t.Fatalf("forgot password: %v", err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	var unused int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM password_resets WHERE user_id = 2 AND used = 0`).Scan(&unused); err != nil {
		t.Fatalf("count resets: %v", err)
	}
	if unused != 1 {
		t.Fatalf("unused reset tokens = %d, want exactly 1", unused)
	}
}

// The probe must answer without authentication so orchestrators can poll it.
func TestHealthzIsPublic(t *testing.T) {
	e := setup(t)

	resp := e.get(t, newHTTPClient(), "/healthz")
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "ok") {
		t.Fatalf("GET /healthz = %d %q, want 200 ok", resp.StatusCode, body)
	}
}
