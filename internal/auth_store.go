package internal

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"errors"
	"time"

	"github.com/go-crypt/x/bcrypt"
)

type panelIdentity struct {
	id           int64
	passwordHash string
	expiresAt    time.Time // populated only for an authenticated token
}

const panelIdentityKey = "meridian-panel-identity"

// verifyPanelLogin returns the same credential generation that was verified.
// A concurrent password change must not let a stale login acquire a new session.
func (d *DB) verifyPanelLogin(ctx context.Context, username, password string) (panelIdentity, error) {
	var identity panelIdentity
	err := d.DB.QueryRowContext(ctx, "SELECT id, password_hash FROM users WHERE username=?", username).
		Scan(&identity.id, &identity.passwordHash)
	if errors.Is(err, sql.ErrNoRows) {
		_ = bcrypt.CompareHashAndPassword(invalidUserPasswordHash, []byte(password))
		return panelIdentity{}, errInvalidCredentials
	}
	if err != nil {
		return panelIdentity{}, err
	}
	if err := bcrypt.CompareHashAndPassword([]byte(identity.passwordHash), []byte(password)); err != nil {
		return panelIdentity{}, errInvalidCredentials
	}
	return identity, nil
}

func (d *DB) panelIdentityByID(ctx context.Context, id int64) (panelIdentity, error) {
	identity := panelIdentity{id: id}
	err := d.DB.QueryRowContext(ctx, "SELECT password_hash FROM users WHERE id=?", id).Scan(&identity.passwordHash)
	return identity, err
}

func (d *DB) authenticatePanel(ctx context.Context, token string) (panelIdentity, error) {
	claims, err := validatePanelToken(token)
	if err != nil {
		return panelIdentity{}, errInvalidCredentials
	}
	identity, err := d.panelIdentityByID(ctx, claims.Sub)
	if errors.Is(err, sql.ErrNoRows) {
		return panelIdentity{}, errInvalidCredentials
	}
	if err != nil {
		return panelIdentity{}, err
	}
	if !hmac.Equal([]byte(claims.Credential), []byte(credentialTag(identity.id, identity.passwordHash))) {
		return panelIdentity{}, errInvalidCredentials
	}
	identity.expiresAt = time.Unix(claims.Exp, 0)
	return identity, nil
}

func (d *DB) changePanelPassword(ctx context.Context, identity panelIdentity, oldPassword, newPassword string) error {
	if err := bcrypt.CompareHashAndPassword([]byte(identity.passwordHash), []byte(oldPassword)); err != nil {
		return errInvalidCredentials
	}
	if err := ValidateAdminPassword(newPassword); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	// Compare and swap to prevent competing online changes or a concurrent
	// CLI reset from overwriting a credential with already stale authority.
	result, err := d.DB.ExecContext(ctx, `UPDATE users SET password_hash=? WHERE id=? AND password_hash=?`,
		string(hash), identity.id, identity.passwordHash)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return errInvalidCredentials
	}
	return nil
}
