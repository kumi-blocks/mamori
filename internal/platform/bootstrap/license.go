package bootstrap

import (
	"context"
	"log/slog"

	"github.com/kumi-blocks/libs/kumi-license/go/license"
	"github.com/kumi-blocks/libs/kumi-runtime/go/app"
)

// NewLicenseChecker reads the license at start: missing, forged or for another product, the process does not start.
// An expired license starts, and only the administrative operations refuse (ADR 04, ADR 12).
func NewLicenseChecker(cfg license.Config, verifier *license.Verifier, logger *slog.Logger) (*license.Checker, error) {
	cfg.Product = productName
	if verifier == nil {
		trusted, err := license.LoadTrustedKeys()
		if err != nil {
			return nil, err
		}
		if verifier, err = license.NewVerifier(trusted); err != nil {
			return nil, err
		}
	}
	return license.NewChecker(cfg, verifier, logger)
}

// addLicenseCheck reads the license file again every LICENSE_CHECK_EVERY, on the side of the process that runs.
func addLicenseCheck(a *app.App, cfg license.Config, checker *license.Checker) error {
	if _, err := checker.RegisterMetrics(); err != nil {
		return err
	}
	loop := app.NewPollingLoop("license-check", cfg.CheckEvery, a.Logger(), checker.Check)
	if a.RunMode().RunsAPI() {
		a.AddAPI(loop)
	} else {
		a.AddWorker(loop)
	}
	return nil
}

// RequireUpgradeLicense refuses a migration with an expired license: it is the upgrade ADR 04 refuses.
func RequireUpgradeLicense(ctx context.Context, cfg license.Config, verifier *license.Verifier, logger *slog.Logger) error {
	checker, err := NewLicenseChecker(cfg, verifier, logger)
	if err != nil {
		return err
	}
	return checker.RequireActive(ctx)
}
