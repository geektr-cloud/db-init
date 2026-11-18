package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/geektr-cloud/db-init/internal/dotenv"
)

func runExec(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("exec requires a command")
	}
	envPath, err := binaryDotEnvPath()
	if err != nil {
		return err
	}
	path, argv, environ, err := prepareExec(envPath, args, os.Environ())
	if err != nil {
		return err
	}
	return syscall.Exec(path, argv, environ)
}

func prepareExec(envPath string, args, inherited []string) (string, []string, []string, error) {
	if len(args) == 0 {
		return "", nil, nil, fmt.Errorf("exec requires a command")
	}
	data, err := os.ReadFile(envPath)
	if err != nil {
		return "", nil, nil, fmt.Errorf("read dotenv %s: %w", envPath, err)
	}
	values, err := dotenv.Parse(data)
	if err != nil {
		return "", nil, nil, fmt.Errorf("parse dotenv %s: %w", envPath, err)
	}

	environ := mergeEnvironment(inherited, values)
	path, err := lookPath(args[0], environmentMap(environ))
	if err != nil {
		return "", nil, nil, err
	}
	return path, args, environ, nil
}

func mergeEnvironment(inherited []string, overrides map[string]string) []string {
	result := make([]string, 0, len(inherited)+len(overrides))
	index := make(map[string]int, len(inherited))
	for _, entry := range inherited {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			result = append(result, entry)
			continue
		}
		if position, exists := index[key]; exists {
			result[position] = key + "=" + value
			continue
		}
		index[key] = len(result)
		result = append(result, key+"="+value)
	}

	newKeys := make([]string, 0, len(overrides))
	for key, value := range overrides {
		if position, exists := index[key]; exists {
			result[position] = key + "=" + value
			continue
		}
		newKeys = append(newKeys, key)
	}
	sort.Strings(newKeys)
	for _, key := range newKeys {
		index[key] = len(result)
		result = append(result, key+"="+overrides[key])
	}
	return result
}

func environmentMap(environ []string) map[string]string {
	values := make(map[string]string, len(environ))
	for _, entry := range environ {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		values[key] = value
	}
	return values
}

func lookPath(file string, env map[string]string) (string, error) {
	if strings.ContainsRune(file, os.PathSeparator) {
		return file, nil
	}
	pathValue, ok := env["PATH"]
	if !ok {
		pathValue = os.Getenv("PATH")
	}
	for _, dir := range filepath.SplitList(pathValue) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, file)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if info.Mode()&0o111 == 0 {
			continue
		}
		return candidate, nil
	}
	return "", fmt.Errorf("executable %q not found in PATH", file)
}
