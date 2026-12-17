// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// record is what Teardown needs beyond the run id: which kubeconfig the
// run's context was merged into. It is written before anything is created,
// so a run that failed halfway is still torn down.
type record struct {
	// MergedInto is the kubeconfig file holding the run's context, "" until
	// it was merged.
	MergedInto string `json:"merged_into,omitempty"`
}

// runIDPattern keeps a run id a safe file and docker name (chaos-lab's are
// chaos-<hex>).
var runIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func checkRunID(runID string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("run id %q: want lowercase letters, digits and dashes", runID)
	}
	return nil
}

func (p *Provider) recordPath(runID string) string {
	return filepath.Join(p.StateDir, "runs", runID+".json")
}

// kubeconfigPath is the run's own kubeconfig, which the descriptor names.
func (p *Provider) kubeconfigPath(runID string) string {
	return filepath.Join(p.StateDir, "runs", runID+".kubeconfig")
}

func (p *Provider) saveRecord(runID string, r record) error {
	path := p.recordPath(runID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// loadRecord returns the run's record, or nil when there is none.
func (p *Provider) loadRecord(runID string) (*record, error) {
	path := p.recordPath(runID)
	b, err := os.ReadFile(path) //nolint:gosec // our own state dir, run id validated
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil //nolint:nilnil // no record is not an error
	}
	if err != nil {
		return nil, err
	}
	var r record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("run record %s: %w", path, err)
	}
	return &r, nil
}

// dropRecord removes the run's record and kubeconfig.
func (p *Provider) dropRecord(runID string) error {
	var errs []error
	for _, path := range []string{p.kubeconfigPath(runID), p.recordPath(runID)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
