package api

import (
	"fmt"
	"os"
	"path/filepath"
)

func validateWorkdir(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("workdir must be an absolute path")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("workdir: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("workdir: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workdir must be an existing directory")
	}
	owned, err := workdirOwned(resolved, info)
	if err != nil {
		return "", fmt.Errorf("workdir owner: %w", err)
	}
	if !owned {
		return "", fmt.Errorf("workdir must belong to the user running mobd")
	}
	return resolved, nil
}
