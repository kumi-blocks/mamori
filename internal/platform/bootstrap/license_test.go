package bootstrap

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-license/go/license"
	"github.com/kumi-blocks/libs/kumi-license/go/license/licensetest"
)

func writeLicense(t *testing.T, issuer *licensetest.Issuer, products []string, expiresAt time.Time) license.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "license.jwt")
	replaceLicense(t, issuer, path, licensetest.BuildLicense(products, time.Now().Add(-48*time.Hour), expiresAt))
	return license.Config{File: path, CheckEvery: time.Hour}
}

func replaceLicense(t *testing.T, issuer *licensetest.Issuer, path string, l license.License) {
	t.Helper()
	writeFile(t, path, issuer.Issue(t, l))
}

func writeFile(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTheLicenseIsCheckedForTheMamoriProduct(t *testing.T) {
	issuer := licensetest.NewIssuer(t)
	logger := slog.New(slog.DiscardHandler)
	if _, err := NewLicenseChecker(writeLicense(t, issuer, []string{"nagare"}, time.Now().Add(time.Hour)), issuer.BuildVerifier(t), logger); err == nil {
		t.Fatal("started with a license for another product")
	}
	if _, err := NewLicenseChecker(license.Config{File: filepath.Join(t.TempDir(), "missing"), CheckEvery: time.Hour}, issuer.BuildVerifier(t), logger); err == nil {
		t.Fatal("started without a license file")
	}
	expired := writeLicense(t, issuer, []string{"mamori"}, time.Now().Add(-time.Hour))
	checker, err := NewLicenseChecker(expired, issuer.BuildVerifier(t), logger)
	if err != nil {
		t.Fatalf("an expired license must still start: %v", err)
	}
	if checker.ReadStatus().State != license.StateExpired {
		t.Fatalf("state = %s", checker.ReadStatus().State)
	}
}

func TestTheUpgradeIsRefusedWithAnExpiredLicense(t *testing.T) {
	issuer := licensetest.NewIssuer(t)
	logger := slog.New(slog.DiscardHandler)
	active := writeLicense(t, issuer, []string{"mamori"}, time.Now().Add(24*time.Hour))
	if err := RequireUpgradeLicense(context.Background(), active, issuer.BuildVerifier(t), logger); err != nil {
		t.Fatalf("active: %v", err)
	}
	expired := writeLicense(t, issuer, []string{"mamori"}, time.Now().Add(-time.Hour))
	if err := RequireUpgradeLicense(context.Background(), expired, issuer.BuildVerifier(t), logger); !errs.HasCode(err, errs.LicenseExpired) {
		t.Fatalf("expired: %v", err)
	}
}

func TestWithoutTrustedKeysTheProductDoesNotStart(t *testing.T) {
	issuer := licensetest.NewIssuer(t)
	cfg := writeLicense(t, issuer, []string{"mamori"}, time.Now().Add(time.Hour))
	if _, err := NewLicenseChecker(cfg, nil, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("trusted a key that is not embedded")
	}
}
