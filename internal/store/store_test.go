package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestDeviceCodeTokenFlow(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "bore.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	expiresAt := time.Now().UTC().Add(10 * time.Minute)
	if err := db.CreateDeviceCode(ctx, "device-hash", "user-code-hash", expiresAt, 5); err != nil {
		t.Fatal(err)
	}

	dc, err := db.DeviceCodeByDeviceHash(ctx, "device-hash")
	if err != nil {
		t.Fatal(err)
	}
	if dc.Status != "pending" {
		t.Fatalf("status = %q, want pending", dc.Status)
	}

	user, err := db.UpsertGitHubUser(ctx, 123, "rselbach")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ApproveDeviceCode(ctx, "user-code-hash", user.ID); err != nil {
		t.Fatal(err)
	}

	dc, err = db.DeviceCodeByUserCodeHash(ctx, "user-code-hash")
	if err != nil {
		t.Fatal(err)
	}
	if dc.Status != "approved" || !dc.UserID.Valid {
		t.Fatalf("device code not approved: status=%q user_id_valid=%v", dc.Status, dc.UserID.Valid)
	}

	if err := db.ConsumeDeviceCode(ctx, dc.ID, "token-hash", user.ID, time.Now().UTC().Add(30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	token, err := db.AccessTokenByHash(ctx, "token-hash")
	if err != nil {
		t.Fatal(err)
	}
	if token.UserID != user.ID {
		t.Fatalf("token user = %d, want %d", token.UserID, user.ID)
	}
}
