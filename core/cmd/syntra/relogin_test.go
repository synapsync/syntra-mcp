package main

import (
	"context"
	"path/filepath"
	"testing"
)

func TestLogoutWithoutAProfileSucceeds(t *testing.T) {
	if err := run(context.Background(), []string{"logout", "--profile-dir", filepath.Join(t.TempDir(), "none")}); err != nil {
		t.Fatalf("logout = %v", err)
	}
}

func TestReloginIsBrowserOnly(t *testing.T) {
	err := run(context.Background(), []string{"relogin", "--method", "otp", "--profile-dir", filepath.Join(t.TempDir(), "none")})
	if err == nil || err.Error() != "relogin uses browser consent; for OTP use login" {
		t.Fatalf("relogin = %v", err)
	}
}
