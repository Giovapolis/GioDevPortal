package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"giodevportal/internal/domain"
	repo "giodevportal/internal/repository/sqlc"
)

const maxProofSize = 25 << 20

var (
	errClaimAlreadyPaid = errors.New("payment claim already paid")
	errClaimAlreadyOpen = errors.New("payment claim already pending")
	errClaimOverBalance = errors.New("payment claim exceeds outstanding balance")
)

// Conditional state transitions. The guard in the WHERE clause (instead of a
// read-then-write) keeps the operation idempotent under concurrent requests.
const (
	sqlClaimMarkPaid = `UPDATE payment_claims
	SET status = 'paid', admin_note = ?, billing_id = ?, reviewed_by = ?, reviewed_at = ?
	WHERE id = ? AND status = 'pending'`

	sqlClaimMarkPending = `UPDATE payment_claims
	SET status = 'pending', admin_note = ?, billing_id = NULL, reviewed_by = ?, reviewed_at = ?
	WHERE id = ? AND status = 'paid'`
)

func (a *App) ClientCreatePaymentClaim(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		http.NotFound(w, r)
		return
	}
	p, ok := a.projectFor(w, r, id)
	if !ok {
		return
	}
	back := "/client/projects/" + fmt.Sprintf("%d", p.ID) + "/finances"

	amount := roundMoney(formFloat(r, "amount", 0))
	if amount <= 0 {
		redirectErr(w, r, back, "El monto del pago debe ser mayor a cero")
		return
	}
	note := strings.TrimSpace(r.FormValue("note"))

	paidBase, _ := a.Q.SumPaidBase(r.Context(), p.ID)
	outstanding := p.BaseCost - asFloat(paidBase)
	if outstanding < 0 {
		outstanding = 0
	}
	if amount > outstanding+0.005 {
		redirectErr(w, r, back, fmt.Sprintf("El monto supera el saldo pendiente del costo base (%.2f %s)", outstanding, p.Currency))
		return
	}

	file, header, err := r.FormFile("proof")
	if err != nil {
		redirectErr(w, r, back, "Adjunta el comprobante del pago")
		return
	}
	defer file.Close()
	if header.Size <= 0 {
		redirectErr(w, r, back, "El comprobante está vacío")
		return
	}
	if header.Size > maxProofSize {
		redirectErr(w, r, back, "El comprobante supera el límite de 25 MB")
		return
	}

	contentType, body, err := sniffUpload(file)
	if err != nil {
		redirectErr(w, r, back, "No se pudo leer el comprobante")
		return
	}
	if !isAllowedProofType(contentType) {
		redirectErr(w, r, back, "El comprobante debe ser un PDF o una imagen (PNG, JPEG, WebP o GIF)")
		return
	}

	ext := safeExt(header.Filename, contentType)
	base := strings.TrimSuffix(filepath.Base(header.Filename), filepath.Ext(header.Filename))
	key := fmt.Sprintf("payments/%d/%d-%s%s", p.ID, time.Now().UnixNano(), domain.Slugify(base), ext)

	if err := a.Store.Put(r.Context(), key, body, header.Size, contentType); err != nil {
		log.Printf("[payments] put %s: %v", key, err)
		redirectErr(w, r, back, "No se pudo subir el comprobante")
		return
	}

	u := userFrom(r.Context())
	if _, err := a.Q.CreatePaymentClaim(r.Context(), repo.CreatePaymentClaimParams{
		ProjectID:        p.ID,
		ClientID:         u.ID,
		Amount:           amount,
		Note:             note,
		ProofKey:         key,
		ProofName:        safeFileName(header.Filename),
		ProofContentType: contentType,
		ProofSize:        header.Size,
		CreatedAt:        domain.Now(),
	}); err != nil {
		_ = a.Store.Delete(r.Context(), key)
		redirectErr(w, r, back, "No se pudo registrar el pago")
		return
	}

	a.logEvent(r.Context(), p.ID, "payment_claimed", fmt.Sprintf("Pago reportado por %s: %.2f %s", u.Name, amount, p.Currency), u.ID)
	amountLabel := fmt.Sprintf("%.2f %s", amount, p.Currency)
	go func(project, client, amountLabel string) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = a.WhatsApp.SendPaymentAlert(ctx, project, client, amountLabel)
	}(p.Name, u.Name, amountLabel)

	redirectMsg(w, r, back, "Pago reportado. Queda pendiente de autorización del administrador.")
}

func (a *App) AdminMarkPaymentPaid(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		http.NotFound(w, r)
		return
	}
	p, ok := a.projectFor(w, r, id)
	if !ok {
		return
	}
	claimID, ok := pathID(r, "claimID")
	if !ok {
		http.NotFound(w, r)
		return
	}
	claim, err := a.Q.GetPaymentClaim(r.Context(), claimID)
	if err != nil || claim.ProjectID != p.ID {
		http.NotFound(w, r)
		return
	}
	if claim.Status == "paid" {
		redirectMsg(w, r, a.workspacePath(p.ID, "finances"), "Este pago ya está marcado como pagado")
		return
	}

	// Money flows are transactional and the status transition is conditional.
	// A plain read-then-write lets two concurrent requests both pass the check
	// and register the same payment twice; the WHERE guard plus RowsAffected
	// turns that race into a rollback.
	back := a.workspacePath(p.ID, "finances")
	adminNote := strings.TrimSpace(r.FormValue("admin_note"))
	u := userFrom(r.Context())
	now := domain.Now()

	err = a.withTx(r.Context(), func(tx *sql.Tx, q *repo.Queries) error {
		current, err := q.GetPaymentClaim(r.Context(), claim.ID)
		if err != nil {
			return err
		}
		if current.Status == "paid" {
			return errClaimAlreadyPaid
		}

		paidBase, err := q.SumPaidBase(r.Context(), p.ID)
		if err != nil {
			return err
		}
		if roundMoney(current.Amount) > remainingBase(p.BaseCost, paidBase)+0.005 {
			return errClaimOverBalance
		}

		reason := "Pago reportado por el cliente"
		if current.Note != "" {
			reason += ": " + current.Note
		}
		billing, err := q.CreateBilling(r.Context(), repo.CreateBillingParams{
			ProjectID:  p.ID,
			Amount:     roundMoney(current.Amount),
			IsExtra:    0,
			Reason:     reason,
			PaidStatus: "paid",
			PaidAt:     sql.NullString{String: now, Valid: true},
			CreatedAt:  now,
		})
		if err != nil {
			return err
		}

		res, err := tx.ExecContext(r.Context(), sqlClaimMarkPaid, adminNote, billing.ID, u.ID, now, current.ID)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return errClaimAlreadyPaid
		}
		return nil
	})

	switch {
	case errors.Is(err, errClaimAlreadyPaid):
		redirectMsg(w, r, back, "Este pago ya está marcado como pagado")
		return
	case errors.Is(err, errClaimOverBalance):
		redirectErr(w, r, back, "El pago supera el saldo pendiente del costo base")
		return
	case err != nil:
		log.Printf("[payments] mark paid claim=%d: %v", claim.ID, err)
		redirectErr(w, r, back, "No se pudo registrar el pago")
		return
	}

	a.logEvent(r.Context(), p.ID, "payment_paid", fmt.Sprintf("Pago marcado como pagado: %.2f %s", roundMoney(claim.Amount), p.Currency), u.ID)
	redirectMsg(w, r, back, "Pago marcado como pagado: se agregó al Pagado y se descontó del saldo del costo base")
}

func (a *App) AdminMarkPaymentPending(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		http.NotFound(w, r)
		return
	}
	p, ok := a.projectFor(w, r, id)
	if !ok {
		return
	}
	claimID, ok := pathID(r, "claimID")
	if !ok {
		http.NotFound(w, r)
		return
	}
	claim, err := a.Q.GetPaymentClaim(r.Context(), claimID)
	if err != nil || claim.ProjectID != p.ID {
		http.NotFound(w, r)
		return
	}
	if claim.Status == "pending" {
		redirectMsg(w, r, a.workspacePath(p.ID, "finances"), "Este pago ya está pendiente")
		return
	}

	back := a.workspacePath(p.ID, "finances")
	adminNote := strings.TrimSpace(r.FormValue("admin_note"))
	u := userFrom(r.Context())
	now := domain.Now()

	err = a.withTx(r.Context(), func(tx *sql.Tx, q *repo.Queries) error {
		current, err := q.GetPaymentClaim(r.Context(), claim.ID)
		if err != nil {
			return err
		}
		if current.Status == "pending" {
			return errClaimAlreadyOpen
		}
		// Delete only the movement this claim created, and only if it still
		// belongs to the project in the URL.
		if current.BillingID.Valid {
			if b, err := q.GetBilling(r.Context(), current.BillingID.Int64); err == nil && b.ProjectID == p.ID {
				if err := q.DeleteBilling(r.Context(), b.ID); err != nil {
					return err
				}
			}
		}
		res, err := tx.ExecContext(r.Context(), sqlClaimMarkPending, adminNote, u.ID, now, current.ID)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return errClaimAlreadyOpen
		}
		return nil
	})

	switch {
	case errors.Is(err, errClaimAlreadyOpen):
		redirectMsg(w, r, back, "Este pago ya está pendiente")
		return
	case err != nil:
		log.Printf("[payments] mark pending claim=%d: %v", claim.ID, err)
		redirectErr(w, r, back, "No se pudo devolver el pago a pendiente")
		return
	}

	a.logEvent(r.Context(), p.ID, "payment_pending", fmt.Sprintf("Pago devuelto a pendiente: %.2f %s", roundMoney(claim.Amount), p.Currency), u.ID)
	redirectMsg(w, r, back, "Pago marcado como pendiente y retirado del Pagado")
}

func (a *App) ServePaymentProof(w http.ResponseWriter, r *http.Request) {
	claimID, ok := pathID(r, "claimID")
	if !ok {
		http.NotFound(w, r)
		return
	}
	claim, err := a.Q.GetPaymentClaim(r.Context(), claimID)
	if err != nil || claim.ProofKey == "" {
		http.NotFound(w, r)
		return
	}
	if _, ok := a.projectFor(w, r, claim.ProjectID); !ok {
		return
	}

	url, err := a.Store.URL(r.Context(), claim.ProofKey)
	if err != nil {
		http.Error(w, "No se pudo generar el enlace del comprobante", http.StatusInternalServerError)
		return
	}
	if strings.HasPrefix(url, "http") {
		http.Redirect(w, r, url, http.StatusTemporaryRedirect)
		return
	}
	rc, err := a.Store.Open(r.Context(), claim.ProofKey)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer rc.Close()

	// The stored type is re-validated here: rows created before type sniffing
	// existed may hold an arbitrary value, and serving "text/html" inline from
	// our own origin would be a stored XSS.
	w.Header().Set("Content-Type", safeServingContentType(claim.ProofContentType))
	w.Header().Set("Content-Disposition", inlineDisposition(claim.ProofContentType, claim.ProofName))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, rc)
}
