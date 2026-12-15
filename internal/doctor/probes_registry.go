package doctor

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/allthingscode/gobot/internal/config"
)

func checkToolRegistries(cfg *config.Config) Result {
	dir := filepath.Join(cfg.StorageRoot(), "sessions")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return Result{Name: "tool registries", OK: true, Detail: "no sessions"}
	}
	if err != nil {
		return registryProbeFailure(dir, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name(), "tool_registry.json")
		if err := validateToolRegistry(path); err != nil {
			return registryProbeFailure(path, err)
		}
	}
	return Result{Name: "tool registries", OK: true, Detail: dir}
}

func validateToolRegistry(path string) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read registry: %w", err)
	}
	var registry struct {
		Executions map[string]string `json:"executions"`
	}
	if err := json.Unmarshal(data, &registry); err != nil {
		return fmt.Errorf("parse registry: %w", err)
	}
	if registry.Executions == nil {
		return fmt.Errorf("invalid registry: executions missing or null")
	}
	return nil
}

func registryProbeFailure(path string, err error) Result {
	return Result{
		Name: "tool registries", Detail: fmt.Sprintf("%s: %v", path, err),
		Remediation: "Inspect the file and move it aside to recover; previously recorded actions may repeat.",
	}
}
