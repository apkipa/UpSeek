package db

import (
	"context"
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

// BootstrapAdmin creates the initial ADMIN when the user table is empty. The
// credentials come from the environment; nothing is written when users exist.
func (db *DB) BootstrapAdmin(ctx context.Context, username, password string) error {
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sys_user").Scan(&n); err != nil {
		return fmt.Errorf("BootstrapAdmin: %w", err)
	}
	if n > 0 {
		return nil
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("BootstrapAdmin: %w", err)
	}
	if _, err := db.ExecContext(ctx,
		"INSERT INTO sys_user (username, password_hash, role, status) VALUES (?, ?, 'ADMIN', 'ACTIVE')",
		username, string(hash)); err != nil {
		return fmt.Errorf("bootstrap admin: %w", err)
	}
	return nil
}
