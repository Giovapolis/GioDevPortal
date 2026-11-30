package handler

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"giodevportal/internal/config"
	"giodevportal/internal/db"
	"giodevportal/internal/domain"
	repo "giodevportal/internal/repository/sqlc"
	"giodevportal/internal/service/auth"
	"giodevportal/internal/service/email"
	render "giodevportal/internal/template"
	"giodevportal/pkg/gemini"
	"giodevportal/pkg/storage"
	"giodevportal/pkg/whatsapp"
)

type testEnv struct {
	app *App
	srv *httptest.Server
	db  *sql.DB
}

func setup(t *testing.T) *testEnv {
	t.Helper()

	cfg := &config.Config{
		Env:               "test",
		ServerAddr:        ":0",
		DBPath:            ":memory:",
		DataDir:           t.TempDir(),
		JWTSecret:         "integration-test-secret-key-1234567890",
		AccessTTL:         15 * time.Minute,
		RefreshTTL:        time.Hour,
		GeminiModel:       "mock",
		EmailFrom:         "test@localhost",
		AppBaseURL:        "http://localhost",
		SeedAdminName:     "Admin Test",
		SeedAdminEmail:    "admin@test.local",
		SeedAdminPassword: "Admin123!",
		SeedDemo:          true,
	}

	conn, err := db.Open(cfg.DBPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	if err := db.Migrate(conn); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	q := repo.New(conn)
	authSvc := auth.New(cfg.JWTSecret, cfg.AccessTTL, cfg.RefreshTTL)
	emailSvc := email.New("", cfg.EmailFrom)
	wa := whatsapp.New("", "", "", "", "", "", "", "")
	gem, err := gemini.New(context.Background(), "", cfg.GeminiModel)
	if err != nil {
		t.Fatalf("gemini: %v", err)
	}
	store, err := storage.NewLocal(filepath.Join(cfg.DataDir, "uploads"))
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	rnd, err := render.New("../../web/templates")
	if err != nil {
		t.Fatalf("renderer: %v", err)
	}

	app := NewApp(cfg, q, conn, authSvc, emailSvc, gem, wa, store, rnd)
	if err := app.Seed(context.Background()); err != nil {
		t.Fatalf("seed: %v", err)
	}

	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)

	return &testEnv{app: app, srv: srv, db: conn}
}

func newHTTPClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Jar: jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: 10 * time.Second,
	}
}

func (e *testEnv) csrf(t *testing.T, c *http.Client) string {
	t.Helper()
	resp, err := c.Get(e.srv.URL + "/login")
	if err != nil {
		t.Fatalf("get login: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	u, _ := url.Parse(e.srv.URL)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == csrfCookie {
			return ck.Value
		}
	}
	t.Fatal("csrf cookie not set")
	return ""
}

func (e *testEnv) login(t *testing.T, c *http.Client, email, password string) string {
	t.Helper()
	token := e.csrf(t, c)
	form := url.Values{}
	form.Set("csrf_token", token)
	form.Set("email", email)
	form.Set("password", password)

	resp, err := c.PostForm(e.srv.URL+"/login", form)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login status = %d, want 303", resp.StatusCode)
	}
	return token
}

func (e *testEnv) post(t *testing.T, c *http.Client, path, token string, values url.Values) *http.Response {
	t.Helper()
	values.Set("csrf_token", token)
	resp, err := c.PostForm(e.srv.URL+path, values)
	if err != nil {
		t.Fatalf("post %s: %v", path, err)
	}
	return resp
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

func (e *testEnv) get(t *testing.T, c *http.Client, path string) *http.Response {
	t.Helper()
	resp, err := c.Get(e.srv.URL + path)
	if err != nil {
		t.Fatalf("get %s: %v", path, err)
	}
	return resp
}

func TestAuthenticationAndRoleIsolation(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	admin := newHTTPClient()
	e.login(t, admin, "admin@test.local", "Admin123!")

	resp := e.get(t, admin, "/admin")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin /admin = %d, want 200", resp.StatusCode)
	}
	body := readBody(t, resp)
	if !strings.Contains(body, "Panel Global") {
		t.Error("admin dashboard missing expected content")
	}

	resp = e.get(t, admin, "/client")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("admin /client = %d, want 403", resp.StatusCode)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	client := newHTTPClient()
	e.login(t, client, "cliente@demo.local", "Cliente123!")

	resp = e.get(t, client, "/client/projects/1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("client project = %d, want 200", resp.StatusCode)
	}
	body = readBody(t, resp)
	if !strings.Contains(body, "Portal de Reservas") {
		t.Error("client dashboard missing project")
	}
	if strings.Contains(body, "Ficha técnica") {
		t.Error("client must not see technical sheet navigation")
	}

	resp = e.get(t, client, "/admin")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("client /admin = %d, want 403", resp.StatusCode)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	anon := newHTTPClient()
	resp = e.get(t, anon, "/admin")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("anon /admin = %d, want 303", resp.StatusCode)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	// seeded demo has an accepted and a current deliverable
	if _, err := e.app.Q.GetCurrentDeliverable(ctx, 1); err != nil {
		t.Fatalf("current deliverable: %v", err)
	}
	accepted, err := e.app.Q.ListAcceptedDeliverables(ctx, 1)
	if err != nil || len(accepted) == 0 {
		t.Fatalf("expected accepted deliverable, got %d (err=%v)", len(accepted), err)
	}
}

func TestKanbanMovePersists(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	admin := newHTTPClient()
	token := e.login(t, admin, "admin@test.local", "Admin123!")

	tasks, err := e.app.Q.ListTasksByProject(ctx, 1)
	if err != nil || len(tasks) == 0 {
		t.Fatalf("list tasks: %v", err)
	}
	task := tasks[0]

	form := url.Values{}
	form.Set("status", domain.TaskDone)
	form.Set("order", "0")
	resp := e.post(t, admin, "/admin/projects/1/kanban/tasks/"+itoa(task.ID)+"/move", token, form)
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("move = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "kanban-board") {
		t.Error("move response missing kanban board partial")
	}

	moved, err := e.app.Q.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if moved.Status != domain.TaskDone {
		t.Fatalf("task status = %q, want %q", moved.Status, domain.TaskDone)
	}
}

func TestCSRFRequiredForMutations(t *testing.T) {
	e := setup(t)

	admin := newHTTPClient()
	e.login(t, admin, "admin@test.local", "Admin123!")

	form := url.Values{}
	form.Set("title", "No CSRF")
	form.Set("status", "backlog")
	resp, err := admin.PostForm(e.srv.URL+"/admin/projects/1/kanban/tasks", form)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
}

func TestClientTicketTriggersNotificationAndPersists(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	client := newHTTPClient()
	token := e.login(t, client, "cliente@demo.local", "Cliente123!")

	current, err := e.app.Q.GetCurrentDeliverable(ctx, 1)
	if err != nil {
		t.Fatalf("current deliverable: %v", err)
	}

	form := url.Values{}
	form.Set("deliverable_id", itoa(current.ID))
	form.Set("message", "El botón de reserva falla en móvil")
	resp := e.post(t, client, "/client/projects/1/deliverables/"+itoa(current.ID)+"/tickets", token, form)
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ticket = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "Nota enviada") {
		t.Errorf("unexpected ticket response: %s", strings.TrimSpace(body))
	}

	tickets, err := e.app.Q.ListTicketsByProject(ctx, 1)
	if err != nil {
		t.Fatalf("list tickets: %v", err)
	}
	found := false
	for _, tk := range tickets {
		if tk.ClientMessage == "El botón de reserva falla en móvil" {
			found = true
		}
	}
	if !found {
		t.Fatal("ticket was not persisted")
	}
}

func TestSRSGenerationCreatesProposalWithoutPublishing(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	admin := newHTTPClient()
	token := e.login(t, admin, "admin@test.local", "Admin123!")

	form := url.Values{}
	form.Set("notes", "Agregar reportes por sucursal y notificaciones al cliente")
	resp := e.post(t, admin, "/admin/projects/1/srs/generate", token, form)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("srs generate = %d, want 303", resp.StatusCode)
	}

	// Generating an update must NOT publish a new version immediately.
	latest, err := e.app.Q.GetLatestSRS(ctx, 1)
	if err != nil {
		t.Fatalf("latest srs: %v", err)
	}
	if latest.Version != 1 {
		t.Fatalf("version = %d, want 1 (no auto-publish)", latest.Version)
	}

	proposal, err := e.app.Q.GetPendingSRSProposal(ctx, 1)
	if err != nil {
		t.Fatalf("pending proposal: %v", err)
	}
	if proposal.AdminApproved != 0 || proposal.ClientApproved != 0 {
		t.Fatalf("proposal should start unauthorized: %+v", proposal)
	}
	if !strings.Contains(proposal.ClientContent, "## Actualización propuesta") {
		t.Fatal("proposal should merge current content with new notes")
	}

	resp = e.post(t, admin, "/admin/projects/1/srs/tasks/generate", token, url.Values{})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("tasks generate = %d, want 303", resp.StatusCode)
	}
	pending, err := e.app.Q.ListPendingProposedTasks(ctx, 1)
	if err != nil || len(pending) == 0 {
		t.Fatalf("pending tasks = %d err=%v", len(pending), err)
	}
}

func TestSRSProposalRequiresBothAuthorizations(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	admin := newHTTPClient()
	adminToken := e.login(t, admin, "admin@test.local", "Admin123!")
	form := url.Values{}
	form.Set("notes", "Agregar reprogramación de reservas")
	resp := e.post(t, admin, "/admin/projects/1/srs/generate", adminToken, form)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("srs generate = %d, want 303", resp.StatusCode)
	}
	proposal, err := e.app.Q.GetPendingSRSProposal(ctx, 1)
	if err != nil {
		t.Fatalf("pending proposal: %v", err)
	}

	// Admin authorization alone must not publish.
	resp = e.post(t, admin, "/admin/projects/1/srs/proposals/"+itoa(proposal.ID)+"/approve", adminToken, url.Values{})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin approve = %d, want 303", resp.StatusCode)
	}
	latest, _ := e.app.Q.GetLatestSRS(ctx, 1)
	if latest.Version != 1 {
		t.Fatalf("version published before client approval: %d", latest.Version)
	}
	afterAdmin, _ := e.app.Q.GetSRSProposal(ctx, proposal.ID)
	if afterAdmin.AdminApproved != 1 || afterAdmin.ClientApproved != 0 {
		t.Fatalf("unexpected approvals after admin: %+v", afterAdmin)
	}

	// Client authorization publishes the version.
	client := newHTTPClient()
	clientToken := e.login(t, client, "cliente@demo.local", "Cliente123!")
	resp = e.post(t, client, "/client/projects/1/srs/proposals/"+itoa(proposal.ID)+"/approve", clientToken, url.Values{})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("client approve = %d, want 303", resp.StatusCode)
	}

	latest, err = e.app.Q.GetLatestSRS(ctx, 1)
	if err != nil {
		t.Fatalf("latest srs: %v", err)
	}
	if latest.Version != 2 {
		t.Fatalf("version = %d, want 2 after both approvals", latest.Version)
	}
	applied, _ := e.app.Q.GetSRSProposal(ctx, proposal.ID)
	if applied.Status != "applied" || !applied.AppliedVersionID.Valid {
		t.Fatalf("proposal not applied: %+v", applied)
	}
}

func TestLoginRateLimit(t *testing.T) {
	e := setup(t)

	c := newHTTPClient()
	token := e.csrf(t, c)

	limited := 0
	for i := 0; i < 8; i++ {
		form := url.Values{}
		form.Set("csrf_token", token)
		form.Set("email", "admin@test.local")
		form.Set("password", "wrong-password")
		resp, err := c.PostForm(e.srv.URL+"/login", form)
		if err != nil {
			t.Fatalf("login attempt: %v", err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited == 0 {
		t.Fatal("expected at least one 429 after burst")
	}
}

func TestKanbanReorderIsContiguous(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	admin := newHTTPClient()
	token := e.login(t, admin, "admin@test.local", "Admin123!")

	now := domain.Now()
	extra, err := e.app.Q.CreateTask(ctx, repo.CreateTaskParams{
		ProjectID:   1,
		Title:       "Tarea extra",
		Description: "",
		Status:      domain.TaskDoing,
		ColumnOrder: 9,
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	form := url.Values{}
	form.Set("status", domain.TaskDoing)
	form.Set("order", "0")
	resp := e.post(t, admin, "/admin/projects/1/kanban/tasks/"+itoa(extra.ID)+"/move", token, form)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("move = %d, want 200", resp.StatusCode)
	}

	col, err := e.app.Q.ListTasksByStatus(ctx, repo.ListTasksByStatusParams{ProjectID: 1, Status: domain.TaskDoing})
	if err != nil {
		t.Fatalf("list column: %v", err)
	}
	if len(col) < 2 {
		t.Fatalf("expected at least 2 tasks, got %d", len(col))
	}
	if col[0].ID != extra.ID {
		t.Fatalf("moved task should be first, got id %d", col[0].ID)
	}
	for i, task := range col {
		if task.ColumnOrder != int64(i) {
			t.Fatalf("column_order not contiguous at %d: got %d", i, task.ColumnOrder)
		}
	}
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}

func (e *testEnv) postMultipart(t *testing.T, c *http.Client, path, token string, fields map[string]string, fileField, filename string, content []byte) *http.Response {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("csrf_token", token); err != nil {
		t.Fatalf("write csrf: %v", err)
	}
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("write field %s: %v", k, err)
		}
	}
	fw, err := mw.CreateFormFile(fileField, filename)
	if err != nil {
		t.Fatalf("create file field: %v", err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+path, &buf)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("post multipart: %v", err)
	}
	return resp
}

func TestClientPaymentClaimPaidAndPendingToggle(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	client := newHTTPClient()
	clientToken := e.login(t, client, "cliente@demo.local", "Cliente123!")

	resp := e.postMultipart(t, client, "/client/projects/1/payments", clientToken,
		map[string]string{"amount": "1200", "note": "Transferencia demo"},
		"proof", "comprobante.pdf", minimalPDF())
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("payment claim = %d, want 303", resp.StatusCode)
	}

	claims, err := e.app.Q.ListPaymentClaimsByProject(ctx, 1)
	if err != nil {
		t.Fatalf("list claims: %v", err)
	}
	var claim *repo.ListPaymentClaimsByProjectRow
	for i := range claims {
		if claims[i].Amount == 1200 {
			claim = &claims[i]
			break
		}
	}
	if claim == nil {
		t.Fatal("new payment claim not found")
	}
	if claim.Status != "pending" {
		t.Fatalf("claim status = %q, want pending", claim.Status)
	}

	admin := newHTTPClient()
	adminToken := e.login(t, admin, "admin@test.local", "Admin123!")
	form := url.Values{}
	form.Set("admin_note", "Verificado")
	resp = e.post(t, admin, "/admin/projects/1/payments/"+itoa(claim.ID)+"/paid", adminToken, form)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("mark paid = %d, want 303", resp.StatusCode)
	}

	paidClaim, err := e.app.Q.GetPaymentClaim(ctx, claim.ID)
	if err != nil {
		t.Fatalf("get claim: %v", err)
	}
	if paidClaim.Status != "paid" || !paidClaim.BillingID.Valid {
		t.Fatalf("claim not paid with billing: %+v", paidClaim)
	}
	paidBase, _ := e.app.Q.SumPaidBase(ctx, 1)
	if asFloat(paidBase) < 3600 {
		t.Fatalf("paid base = %v, want >= 3600", asFloat(paidBase))
	}

	// Toggle back to pending: removes the billing and lowers paid base.
	resp = e.post(t, admin, "/admin/projects/1/payments/"+itoa(claim.ID)+"/pending", adminToken, url.Values{})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	pendingClaim, _ := e.app.Q.GetPaymentClaim(ctx, claim.ID)
	if pendingClaim.Status != "pending" || pendingClaim.BillingID.Valid {
		t.Fatalf("claim not returned to pending: %+v", pendingClaim)
	}
	paidBase, _ = e.app.Q.SumPaidBase(ctx, 1)
	if asFloat(paidBase) != 2400 {
		t.Fatalf("paid base after pending = %v, want 2400", asFloat(paidBase))
	}
}

func TestAdminCannotUploadResources(t *testing.T) {
	e := setup(t)

	admin := newHTTPClient()
	token := e.login(t, admin, "admin@test.local", "Admin123!")

	resp := e.postMultipart(t, admin, "/admin/projects/1/resources", token, map[string]string{}, "file", "x.txt", []byte("x"))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusSeeOther {
		t.Fatalf("admin upload unexpectedly allowed: %d", resp.StatusCode)
	}
}

func TestAdminDeletesClientResource(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	client := newHTTPClient()
	clientToken := e.login(t, client, "cliente@demo.local", "Cliente123!")
	resp := e.postMultipart(t, client, "/client/projects/1/resources", clientToken, map[string]string{}, "file", "manual.txt", []byte("manual"))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("upload = %d, want 303", resp.StatusCode)
	}

	resources, err := e.app.Q.ListResources(ctx, 1)
	if err != nil || len(resources) != 1 {
		t.Fatalf("resources = %d, err=%v", len(resources), err)
	}

	admin := newHTTPClient()
	adminToken := e.login(t, admin, "admin@test.local", "Admin123!")
	resp = e.post(t, admin, "/admin/projects/1/resources/"+itoa(resources[0].ID)+"/delete", adminToken, url.Values{})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete = %d, want 303", resp.StatusCode)
	}

	after, err := e.app.Q.ListResources(ctx, 1)
	if err != nil || len(after) != 0 {
		t.Fatalf("resources after delete = %d, err=%v", len(after), err)
	}
}

func TestClientSRSRequestApprovedCreatesVersion(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	client := newHTTPClient()
	clientToken := e.login(t, client, "cliente@demo.local", "Cliente123!")
	form := url.Values{}
	form.Set("content", "Agregar caso de uso: reprogramar reserva hasta 24 horas antes.")
	resp := e.post(t, client, "/client/projects/1/requests", clientToken, form)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("request = %d, want 303", resp.StatusCode)
	}

	requests, err := e.app.Q.ListPendingSRSRequests(ctx, 1)
	if err != nil || len(requests) != 1 {
		t.Fatalf("pending requests = %d, err=%v", len(requests), err)
	}

	admin := newHTTPClient()
	adminToken := e.login(t, admin, "admin@test.local", "Admin123!")
	resp = e.post(t, admin, "/admin/projects/1/srs/requests/"+itoa(requests[0].ID)+"/approve", adminToken, url.Values{})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("approve request = %d, want 303", resp.StatusCode)
	}

	latest, err := e.app.Q.GetLatestSRS(ctx, 1)
	if err != nil {
		t.Fatalf("latest srs: %v", err)
	}
	if latest.Version != 2 {
		t.Fatalf("version = %d, want 2", latest.Version)
	}
	if !strings.Contains(latest.ClientContent, "reprogramar reserva") {
		t.Fatal("approved client request not applied to SRS")
	}

	approved, err := e.app.Q.GetSRSRequest(ctx, requests[0].ID)
	if err != nil || approved.Status != "approved" || !approved.SrsVersionID.Valid {
		t.Fatalf("request not approved: %+v err=%v", approved, err)
	}
}

func TestKanbanAssignSRSVersionAndValidate(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	admin := newHTTPClient()
	token := e.login(t, admin, "admin@test.local", "Admin123!")

	form := url.Values{}
	form.Set("srs_version_id", "1")
	resp := e.post(t, admin, "/admin/projects/1/kanban/srs", token, form)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("assign version = %d, want 303", resp.StatusCode)
	}
	project, err := e.app.Q.GetProject(ctx, 1)
	if err != nil || !project.KanbanSrsVersionID.Valid || project.KanbanSrsVersionID.Int64 != 1 {
		t.Fatalf("kanban srs version not set: %+v err=%v", project, err)
	}

	before, _ := e.app.Q.ListPendingProposedTasks(ctx, 1)
	resp = e.post(t, admin, "/admin/projects/1/kanban/validate", token, url.Values{})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("validate backlog = %d, want 303", resp.StatusCode)
	}
	after, _ := e.app.Q.ListPendingProposedTasks(ctx, 1)
	if len(after) <= len(before) {
		t.Fatalf("expected new proposals, before=%d after=%d", len(before), len(after))
	}
	for _, pt := range after {
		if pt.SrsVersionID.Valid && pt.SrsVersionID.Int64 == 1 {
			return
		}
	}
	t.Fatal("expected proposals linked to SRS v1")
}

func TestCurrencyIsAlwaysMXN(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	admin := newHTTPClient()
	token := e.login(t, admin, "admin@test.local", "Admin123!")

	form := url.Values{}
	form.Set("name", "Proyecto MXN")
	form.Set("client_id", "2")
	form.Set("base_cost", "1000")
	form.Set("currency", "USD")
	resp := e.post(t, admin, "/admin/projects", token, form)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	projects, err := e.app.Q.ListProjects(ctx)
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	found := false
	for _, p := range projects {
		if p.Name == "Proyecto MXN" {
			found = true
			if p.Currency != "MXN" {
				t.Fatalf("currency = %q, want MXN", p.Currency)
			}
		}
	}
	if !found {
		t.Fatal("project not created")
	}
}

// minimalPDF returns bytes that http.DetectContentType identifies as
// application/pdf, which is what the payment-proof allowlist accepts.
func minimalPDF() []byte {
	return []byte("%PDF-1.4\n1 0 obj\n<< /Type /Catalog >>\nendobj\ntrailer\n<< /Root 1 0 R >>\n%%EOF\n")
}

// A receipt must never accept active content: the stored type is what the admin
// would later load from our own origin.
func TestPaymentProofRejectsActiveContent(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	client := newHTTPClient()
	token := e.login(t, client, "cliente@demo.local", "Cliente123!")

	payload := []byte("<html><body><script>alert(document.domain)</script></body></html>")
	resp := e.postMultipart(t, client, "/client/projects/1/payments", token,
		map[string]string{"amount": "150", "note": "intento de html"},
		"proof", "comprobante.html", payload)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	claims, err := e.app.Q.ListPaymentClaimsByProject(ctx, 1)
	if err != nil {
		t.Fatalf("list claims: %v", err)
	}
	for _, c := range claims {
		if c.Amount == 150 {
			t.Fatalf("claim with HTML proof must be rejected, found amount=150 type=%q", c.ProofContentType)
		}
	}
}

// Rows stored before type sniffing existed may hold text/html. Serving them must
// degrade to an opaque download, never inline HTML on our origin.
func TestPaymentProofServedAsDownloadNotInline(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	key := "payments/1/legacy-proof.html"
	payload := []byte("<html><script>alert(document.cookie)</script></html>")
	if err := e.app.Store.Put(ctx, key, bytes.NewReader(payload), int64(len(payload)), "text/html"); err != nil {
		t.Fatalf("put: %v", err)
	}
	claim, err := e.app.Q.CreatePaymentClaim(ctx, repo.CreatePaymentClaimParams{
		ProjectID:        1,
		ClientID:         2,
		Amount:           1,
		Note:             "legacy row",
		ProofKey:         key,
		ProofName:        "legacy-proof.html",
		ProofContentType: "text/html",
		ProofSize:        int64(len(payload)),
		CreatedAt:        domain.Now(),
	})
	if err != nil {
		t.Fatalf("create claim: %v", err)
	}

	admin := newHTTPClient()
	e.login(t, admin, "admin@test.local", "Admin123!")

	resp := e.get(t, admin, "/payment-proofs/"+itoa(claim.ID))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(ct, "text/html") {
		t.Fatalf("content-type = %q; must never be text/html", ct)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Fatalf("content-disposition = %q, want attachment", cd)
	}
}

// A resource uploaded as HTML must be stored as an opaque binary so neither the
// local download nor the R2 presigned URL can render it as markup.
func TestResourceUploadNeutralizesActiveContent(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	client := newHTTPClient()
	token := e.login(t, client, "cliente@demo.local", "Cliente123!")

	payload := []byte("<html><script>alert(1)</script></html>")
	resp := e.postMultipart(t, client, "/client/projects/1/resources", token, nil,
		"file", "logo.html", payload)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	rows, err := e.app.Q.ListResourcesWithUploader(ctx, 1)
	if err != nil {
		t.Fatalf("list resources: %v", err)
	}
	var key string
	for _, r := range rows {
		if r.FileName == "logo.html" {
			if baseContentType(r.ContentType) == "text/html" {
				t.Fatalf("stored content type = %q; must be neutralized", r.ContentType)
			}
			key = r.R2Key
		}
	}
	if key == "" {
		t.Fatal("resource not stored")
	}

	download := e.get(t, client, "/files/"+key)
	defer download.Body.Close()
	if cd := download.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Fatalf("content-disposition = %q, want attachment", cd)
	}
}

// The form carries version_id, so a request against project B must not be able to
// overwrite project A's SRS.
func TestSRSSaveRejectsVersionFromAnotherProject(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	admin := newHTTPClient()
	token := e.login(t, admin, "admin@test.local", "Admin123!")

	create := url.Values{}
	create.Set("name", "Otro proyecto")
	create.Set("client_id", "2")
	resp := e.post(t, admin, "/admin/projects", token, create)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	var secondID int64
	projects, err := e.app.Q.ListProjects(ctx)
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	for _, p := range projects {
		if p.Name == "Otro proyecto" {
			secondID = p.ID
		}
	}
	if secondID == 0 {
		t.Fatal("second project not created")
	}

	before, err := e.app.Q.GetSRSVersion(ctx, 1)
	if err != nil {
		t.Fatalf("get version: %v", err)
	}

	edit := url.Values{}
	edit.Set("version_id", "1")
	edit.Set("client_content", "contenido secuestrado")
	edit.Set("dev_content", "contenido secuestrado")
	resp = e.post(t, admin, "/admin/projects/"+itoa(secondID)+"/srs/save", token, edit)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	after, err := e.app.Q.GetSRSVersion(ctx, 1)
	if err != nil {
		t.Fatalf("get version: %v", err)
	}
	if after.ClientContent != before.ClientContent || after.DevContent != before.DevContent {
		t.Fatal("SRS of another project was overwritten through the project URL")
	}
}

func TestApproveProposedTaskIsIdempotent(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	pending, err := e.app.Q.ListPendingProposedTasks(ctx, 1)
	if err != nil || len(pending) == 0 {
		t.Fatalf("expected a seeded pending proposal: %v", err)
	}
	proposal := pending[0]

	admin := newHTTPClient()
	token := e.login(t, admin, "admin@test.local", "Admin123!")
	before, _ := e.app.Q.ListTasksByProject(ctx, 1)

	for i := 0; i < 2; i++ {
		resp := e.post(t, admin, "/admin/projects/1/proposed/"+itoa(proposal.ID)+"/approve", token, url.Values{})
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	after, _ := e.app.Q.ListTasksByProject(ctx, 1)
	if len(after) != len(before)+1 {
		t.Fatalf("tasks = %d, want %d (a replayed approval must not duplicate)", len(after), len(before)+1)
	}
}

func TestMarkPaidTwiceDoesNotDoubleBill(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	client := newHTTPClient()
	clientToken := e.login(t, client, "cliente@demo.local", "Cliente123!")
	resp := e.postMultipart(t, client, "/client/projects/1/payments", clientToken,
		map[string]string{"amount": "300", "note": "doble clic"},
		"proof", "comprobante.pdf", minimalPDF())
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	claims, err := e.app.Q.ListPaymentClaimsByProject(ctx, 1)
	if err != nil {
		t.Fatalf("list claims: %v", err)
	}
	var claimID int64
	for _, c := range claims {
		if c.Amount == 300 {
			claimID = c.ID
		}
	}
	if claimID == 0 {
		t.Fatal("claim not created")
	}

	admin := newHTTPClient()
	adminToken := e.login(t, admin, "admin@test.local", "Admin123!")
	for i := 0; i < 2; i++ {
		resp = e.post(t, admin, "/admin/projects/1/payments/"+itoa(claimID)+"/paid", adminToken, url.Values{})
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	billings, err := e.app.Q.ListBillings(ctx, 1)
	if err != nil {
		t.Fatalf("list billings: %v", err)
	}
	movements := 0
	for _, b := range billings {
		if b.Amount == 300 {
			movements++
		}
	}
	if movements != 1 {
		t.Fatalf("billings of 300 = %d, want exactly 1", movements)
	}
	paidBase, _ := e.app.Q.SumPaidBase(ctx, 1)
	if got := asFloat(paidBase); got != 2700 {
		t.Fatalf("paid base = %v, want 2700 (2400 seeded + 300 once)", got)
	}
}

func TestPaymentAmountNaNIsRejected(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	client := newHTTPClient()
	token := e.login(t, client, "cliente@demo.local", "Cliente123!")
	resp := e.postMultipart(t, client, "/client/projects/1/payments", token,
		map[string]string{"amount": "NaN", "note": "nan-payload"},
		"proof", "comprobante.pdf", minimalPDF())
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	claims, err := e.app.Q.ListPaymentClaimsByProject(ctx, 1)
	if err != nil {
		t.Fatalf("list claims: %v", err)
	}
	for _, c := range claims {
		if c.Note == "nan-payload" || math.IsNaN(c.Amount) || math.IsInf(c.Amount, 0) {
			t.Fatalf("non-finite amount persisted: note=%q amount=%v", c.Note, c.Amount)
		}
	}
}

func TestMustChangePasswordBlocksPortal(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	u, err := e.app.Q.GetUserByEmail(ctx, "cliente@demo.local")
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
		ID:                 u.ID,
	}); err != nil {
		t.Fatalf("update user: %v", err)
	}

	client := newHTTPClient()
	e.login(t, client, "cliente@demo.local", "Cliente123!")

	resp := e.get(t, client, "/client")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("/client status = %d, want a redirect to /change-password", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/change-password" {
		t.Fatalf("Location = %q, want /change-password", loc)
	}
}

// X-Forwarded-For is attacker-controlled unless the app runs behind a trusted
// proxy, so it must not reset the rate limiter.
func TestRateLimitNotBypassedByForwardedHeaders(t *testing.T) {
	e := setup(t)

	c := newHTTPClient()
	token := e.csrf(t, c)

	limited := false
	for i := 0; i < 15; i++ {
		form := url.Values{}
		form.Set("csrf_token", token)
		form.Set("email", "admin@test.local")
		form.Set("password", "incorrecta")
		req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/login", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Forwarded-For", "203.0.113."+strconv.Itoa(i))
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("login attempt: %v", err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("rate limit bypassed by rotating X-Forwarded-For")
	}
}

func TestTempPasswordNotExposedInURL(t *testing.T) {
	e := setup(t)

	admin := newHTTPClient()
	token := e.login(t, admin, "admin@test.local", "Admin123!")

	form := url.Values{}
	form.Set("name", "Cliente Nuevo")
	form.Set("email", "nuevo@demo.local")
	resp := e.post(t, admin, "/admin/clients", token, form)

	if loc := resp.Header.Get("Location"); strings.Contains(loc, "msg=") || strings.Contains(loc, "Contrase") {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		t.Fatalf("temporary password leaked in redirect location: %q", loc)
	}
	body := readBody(t, resp)
	if !strings.Contains(body, "Contraseña temporal generada") {
		t.Fatal("the one-time password panel was not rendered")
	}
}
