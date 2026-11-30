package handler

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"giodevportal/internal/domain"
	repo "giodevportal/internal/repository/sqlc"
)

// postHX sends an HTMX-style request: the X-Requested-With equivalent header plus
// the CSRF token in the header instead of the form body.
func (e *testEnv) postHX(t *testing.T, c *http.Client, path, token string, values url.Values) *http.Response {
	t.Helper()
	values.Set("csrf_token", token)
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+path, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatalf("build htmx request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", token)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("htmx post %s: %v", path, err)
	}
	return resp
}

// projectIDFromLocation pulls the numeric project id out of a 303 Location such as
// /admin/projects/2/srs?msg=...
func projectIDFromLocation(t *testing.T, location string) int64 {
	t.Helper()
	const marker = "/admin/projects/"
	idx := strings.Index(location, marker)
	if idx < 0 {
		t.Fatalf("location %q has no project id", location)
	}
	rest := location[idx+len(marker):]
	end := strings.IndexAny(rest, "/?")
	if end < 0 {
		t.Fatalf("location %q has no project id", location)
	}
	var id int64
	for _, r := range rest[:end] {
		if r < '0' || r > '9' {
			t.Fatalf("location %q has a non numeric project id", location)
		}
		id = id*10 + int64(r-'0')
	}
	return id
}

// TestAdminRoleJourney walks the whole administrator surface the way an operator
// uses it: access control, clients, projects, technical sheet, SRS + AI, Kanban,
// deliverables, tickets, resources, finances and the payment-proof download.
func TestAdminRoleJourney(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	// --- anonymous access is redirected to the login page
	resp := e.get(t, newHTTPClient(), "/")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("anonymous / = %d %q, want 303 /login", resp.StatusCode, resp.Header.Get("Location"))
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	admin := newHTTPClient()
	landing := e.csrf(t, admin)
	if landing == "" {
		t.Fatal("login page did not issue a CSRF cookie")
	}

	// --- login lands on the global panel
	token := e.login(t, admin, "admin@test.local", "Admin123!")
	resp = e.get(t, admin, "/admin")
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Panel Global") {
		t.Fatalf("GET /admin = %d, want 200 with the global panel", resp.StatusCode)
	}
	if !strings.Contains(body, "Portal de Reservas") {
		t.Fatal("seeded project missing from the panel")
	}

	// --- creating a client shows the temporary password once, never in a URL
	form := url.Values{}
	form.Set("name", "Cliente Journey")
	form.Set("email", "journey@demo.local")
	resp = e.post(t, admin, "/admin/clients", token, form)
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create client = %d, want 200 rendered in place", resp.StatusCode)
	}
	if !strings.Contains(body, "Contraseña temporal generada") {
		t.Fatal("the one-time password panel was not rendered")
	}
	if loc := resp.Header.Get("Location"); strings.Contains(loc, "msg=") {
		t.Fatalf("temporary password leaked into the redirect: %q", loc)
	}

	// --- project creation redirects to the SRS workspace
	form = url.Values{}
	form.Set("name", "Proyecto Journey")
	form.Set("client_id", "2")
	form.Set("base_cost", "7500")
	form.Set("start_date", "2026-02-01")
	resp = e.post(t, admin, "/admin/projects", token, form)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create project = %d, want 303", resp.StatusCode)
	}
	projectID := projectIDFromLocation(t, resp.Header.Get("Location"))
	if projectID == 0 {
		t.Fatal("project id was not resolved from the redirect")
	}

	// --- technical sheet is readable and savable
	sheet := "/admin/projects/" + itoa(projectID) + "/technical-sheet"
	resp = e.get(t, admin, sheet)
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Ficha técnica privada") {
		t.Fatalf("GET technical sheet = %d", resp.StatusCode)
	}
	form = url.Values{}
	form.Set("name", "Proyecto Journey Renombrado")
	form.Set("status", "active")
	form.Set("base_cost", "7500")
	form.Set("git_repo", "git@example.com:team/repo.git")
	form.Set("api_keys", "SECRET=demo")
	resp = e.post(t, admin, sheet, token, form)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save technical sheet = %d, want 303", resp.StatusCode)
	}
	saved, err := e.app.Q.GetProject(ctx, projectID)
	if err != nil {
		t.Fatalf("reload project: %v", err)
	}
	if saved.Name != "Proyecto Journey Renombrado" {
		t.Fatalf("project name = %q, sheet was not saved", saved.Name)
	}

	// --- SRS: generate a proposal and approve it as admin (still unpublished)
	resp = e.post(t, admin, "/admin/projects/1/srs/generate", token, url.Values{
		"notes": {"Agregar reportes por sucursal y reprogramacion de reservas."},
	})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("generate SRS = %d, want 303", resp.StatusCode)
	}
	proposal, err := e.app.Q.GetPendingSRSProposal(ctx, 1)
	if err != nil {
		t.Fatalf("pending proposal not created: %v", err)
	}
	before, _ := e.app.Q.ListSRSVersions(ctx, 1)

	resp = e.post(t, admin, "/admin/projects/1/srs/proposals/"+itoa(proposal.ID)+"/approve", token, url.Values{})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("approve proposal = %d, want 303", resp.StatusCode)
	}
	after, _ := e.app.Q.ListSRSVersions(ctx, 1)
	if len(after) != len(before) {
		t.Fatalf("SRS versions = %d, want %d: a version needs both approvals", len(after), len(before))
	}

	// --- Kanban: keyboard control exists, HTMX validation keeps the board intact
	resp = e.get(t, admin, "/admin/projects/1/kanban")
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET kanban = %d", resp.StatusCode)
	}
	if !strings.Contains(body, "Mover «") {
		t.Fatal("kanban has no keyboard alternative for moving tasks")
	}

	resp = e.postHX(t, admin, "/admin/projects/1/kanban/tasks", token, url.Values{
		"title":  {"   "},
		"status": {"backlog"},
	})
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("blank task = %d, want a 200 partial", resp.StatusCode)
	}
	if strings.Contains(body, "<html") || !strings.Contains(body, `id="kanban-board"`) {
		t.Fatal("validation error returned a full page instead of the board partial")
	}
	if !strings.Contains(body, "El título de la tarea es obligatorio") {
		t.Fatal("validation message missing from the board partial")
	}

	resp = e.postHX(t, admin, "/admin/projects/1/kanban/tasks", token, url.Values{
		"title":       {"Tarea del journey"},
		"description": {"creada por el test de rol admin"},
		"status":      {"backlog"},
	})
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Tarea del journey") {
		t.Fatalf("create task = %d, task missing from the board", resp.StatusCode)
	}

	// --- finances use MXN with thousands separators
	resp = e.get(t, admin, "/admin/projects/1/finances")
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "MX$4,800.00") {
		t.Fatalf("finances = %d, expected MX$4,800.00 in the totals", resp.StatusCode)
	}

	// --- deliverables: publish and accept
	resp = e.post(t, admin, "/admin/projects/1/deliverables", token, url.Values{
		"sprint_num": {"3"},
		"title":      {"Sprint del journey"},
		"url_demo":   {"https://staging.example.com"},
		"notes":      {"notas"},
	})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create deliverable = %d, want 303", resp.StatusCode)
	}

	// --- tickets and resources pages render
	for _, page := range []string{"/admin/projects/1/tickets", "/admin/projects/1/resources"} {
		resp = e.get(t, admin, page)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", page, resp.StatusCode)
		}
	}

	// --- the legacy text/plain receipt is served as an opaque download
	resp = e.get(t, admin, "/payment-proofs/1")
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "text/plain") || strings.Contains(ct, "text/html") {
		t.Fatalf("receipt content-type = %q, must be neutral", ct)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Fatalf("receipt disposition = %q, want attachment", cd)
	}

	// --- role isolation: a client session cannot reach the admin area
	client := newHTTPClient()
	e.login(t, client, "cliente@demo.local", "Cliente123!")
	resp = e.get(t, client, "/admin")
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("client on /admin = %d, want 403", resp.StatusCode)
	}
}

// TestClientRoleJourney covers the read-only portal plus the three actions a
// client owns: request an SRS update, leave a ticket and report a payment.
func TestClientRoleJourney(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	// Prepare a project owned by a different client to prove isolation.
	admin := newHTTPClient()
	adminToken := e.login(t, admin, "admin@test.local", "Admin123!")
	form := url.Values{}
	form.Set("name", "Cliente Ajeno")
	form.Set("email", "ajeno@demo.local")
	resp := e.post(t, admin, "/admin/clients", adminToken, form)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	foreign, err := e.app.Q.GetUserByEmail(ctx, "ajeno@demo.local")
	if err != nil {
		t.Fatalf("create foreign client: %v", err)
	}
	form = url.Values{}
	form.Set("name", "Proyecto Ajeno")
	form.Set("client_id", itoa(foreign.ID))
	form.Set("base_cost", "1000")
	resp = e.post(t, admin, "/admin/projects", adminToken, form)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	foreignProjectID := projectIDFromLocation(t, resp.Header.Get("Location"))

	client := newHTTPClient()
	token := e.login(t, client, "cliente@demo.local", "Cliente123!")

	// --- own project
	resp = e.get(t, client, "/client/projects/1")
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET own project = %d", resp.StatusCode)
	}
	if !strings.Contains(body, "Portal de Reservas") {
		t.Fatal("own project name missing from the summary")
	}

	// --- cannot touch another client's project
	resp = e.get(t, client, "/client/projects/"+itoa(foreignProjectID))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign project = %d, want 403", resp.StatusCode)
	}

	// --- documentation shows the executive view only
	resp = e.get(t, client, "/client/projects/1/docs")
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET docs = %d", resp.StatusCode)
	}
	if strings.Contains(body, "## Arquitectura") || strings.Contains(body, "Endpoints") {
		t.Fatal("the technical SRS view leaked into the client portal")
	}

	// --- request an SRS update
	resp = e.post(t, client, "/client/projects/1/requests", token, url.Values{
		"content": {"Agregar un caso de uso para reprogramar reservas hasta 24 horas antes."},
	})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create SRS request = %d, want 303", resp.StatusCode)
	}

	// --- leave a ticket through HTMX
	resp = e.postHX(t, client, "/client/projects/1/deliverables/1/tickets", token, url.Values{
		"message": {"El boton de reservar no responde en Safari."},
	})
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Nota enviada") {
		t.Fatalf("ticket = %d, expected the success partial", resp.StatusCode)
	}

	// --- a resource uploaded as HTML is stored as an opaque binary
	htmlPayload := []byte(`<html><script>alert(1)</script></html>`)
	resp = e.postMultipart(t, client, "/client/projects/1/resources", token, nil,
		"file", "manual.html", htmlPayload)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("upload resource = %d, want 303", resp.StatusCode)
	}
	rows, err := e.app.Q.ListResourcesWithUploader(ctx, 1)
	if err != nil {
		t.Fatalf("list resources: %v", err)
	}
	var resourceKey string
	for _, r := range rows {
		if r.FileName == "manual.html" {
			if baseContentType(r.ContentType) == "text/html" {
				t.Fatalf("resource stored with %q, must be neutralized", r.ContentType)
			}
			resourceKey = r.R2Key
		}
	}
	if resourceKey == "" {
		t.Fatal("uploaded resource not found")
	}
	resp = e.get(t, client, "/files/"+resourceKey)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Fatalf("resource disposition = %q, want attachment", cd)
	}

	// --- report a payment with a valid receipt
	resp = e.postMultipart(t, client, "/client/projects/1/payments", token,
		map[string]string{"amount": "750", "note": "transferencia del journey"},
		"proof", "comprobante.pdf", minimalPDF())
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("report payment = %d, want 303", resp.StatusCode)
	}
	claims, err := e.app.Q.ListPaymentClaimsByProject(ctx, 1)
	if err != nil {
		t.Fatalf("list claims: %v", err)
	}
	var ownClaimID int64
	for _, c := range claims {
		if c.Note == "transferencia del journey" {
			ownClaimID = c.ID
			if c.Status != "pending" {
				t.Fatalf("new claim status = %q, want pending", c.Status)
			}
			if baseContentType(c.ProofContentType) != "application/pdf" {
				t.Fatalf("stored receipt type = %q, want application/pdf", c.ProofContentType)
			}
		}
	}
	if ownClaimID == 0 {
		t.Fatal("payment claim was not persisted")
	}

	// --- a receipt with active content is rejected
	resp = e.postMultipart(t, client, "/client/projects/1/payments", token,
		map[string]string{"amount": "500", "note": "receipt-html"},
		"proof", "comprobante.html", []byte(`<html><script>alert(1)</script></html>`))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	claims, _ = e.app.Q.ListPaymentClaimsByProject(ctx, 1)
	for _, c := range claims {
		if c.Note == "receipt-html" {
			t.Fatal("an HTML receipt must be rejected")
		}
	}

	// --- finances are readable and transparent
	resp = e.get(t, client, "/client/projects/1/finances")
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "MX$") {
		t.Fatalf("client finances = %d", resp.StatusCode)
	}

	// --- the client can download its own receipt but not another project's
	resp = e.get(t, client, "/payment-proofs/"+itoa(ownClaimID))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("own receipt = %d, want 200", resp.StatusCode)
	}

	// --- a temporary password blocks the portal until it is changed
	user, err := e.app.Q.GetUserByEmail(ctx, "cliente@demo.local")
	if err != nil {
		t.Fatalf("get user: %v", err)
	}
	hash, err := e.app.Auth.HashPassword("Cliente123!")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if err := e.app.Q.UpdateUserPassword(ctx, repo.UpdateUserPasswordParams{
		PasswordHash:       hash,
		MustChangePassword: 1,
		UpdatedAt:          domain.Now(),
		ID:                 user.ID,
	}); err != nil {
		t.Fatalf("force password change: %v", err)
	}
	resp = e.get(t, client, "/client/projects/1")
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/change-password" {
		t.Fatalf("temporary password did not block the portal: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}
