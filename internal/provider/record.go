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
	"strings"
)

// record is what Teardown needs beyond the run id, which kubeconfig the
// run's context was merged into, and what a sweep needs to tell whether the
// run is still somebody's. It is written before anything is created, so a
// run that failed halfway is still torn down.
type record struct {
	// MergedInto is the kubeconfig file holding the run's context, "" until
	// it was merged.
	MergedInto string `json:"merged_into,omitempty"`
	// PID is the provider process that owns the run; 0 is unknown.
	PID int `json:"pid,omitempty"`
	// Images are the images docker built for the run alone, and Registry
	// the prefix of the names they were pushed under: Teardown removes both.
	Images   []string `json:"images,omitempty"`
	Registry string   `json:"registry,omitempty"`
	// Kept is set when chaos-lab shut the provider down without tearing the
	// run down (-keep): the cluster stands until `k3s-provider teardown`.
	Kept bool `json:"kept,omitempty"`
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

// What a run with a compose project keeps beside its record.
const (
	composeFile     = ".compose.yaml"     // the scenario's declared environment, rendered
	composeConfig   = ".kind-compose.yml" // the target: the run's cluster
	composeState    = ".kind-compose"     // kind-compose's own state for the project
	composeKeysFile = ".static-keys.yaml" // the compose override giving services their static keys
	kindAWSProject  = ".kind-aws"         // the services' kind-compose project (kindaws.Target)
)

// runPath is one of the run's files beside its record.
func (p *Provider) runPath(runID, suffix string) string {
	return filepath.Join(p.StateDir, "runs", runID+suffix)
}

// kubeconfigPath is the run's own kubeconfig, which the descriptor names.
func (p *Provider) kubeconfigPath(runID string) string { return p.runPath(runID, ".kubeconfig") }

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

// records returns every run record in the state dir by run id.
func (p *Provider) records() (map[string]record, error) {
	ents, err := os.ReadDir(filepath.Join(p.StateDir, "runs"))
	recs := map[string]record{}
	if errors.Is(err, os.ErrNotExist) {
		return recs, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || checkRunID(id) != nil {
			continue
		}
		r, err := p.loadRecord(id)
		if err != nil || r == nil {
			continue
		}
		recs[id] = *r
	}
	return recs, nil
}

// dropRecord removes the run's record and what is beside it, the record last.
func (p *Provider) dropRecord(runID string) error {
	var errs []error
	for _, path := range []string{
		p.kubeconfigPath(runID), p.runPath(runID, composeFile), p.runPath(runID, composeConfig),
		p.runPath(runID, composeState), p.runPath(runID, composeKeysFile),
		p.runPath(runID, kindAWSProject),
	} {
		if err := os.RemoveAll(path); err != nil {
			errs = append(errs, err)
		}
	}
	if err := os.Remove(p.recordPath(runID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
