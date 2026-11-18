package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/geektr-cloud/db-init/internal/dotenv"
)

func runPatchDotEnv(args []string) error {
	var from string
	fromSet := false
	var positional []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			fmt.Fprint(os.Stdout, usage)
			return nil
		case arg == "--from" || arg == "-from":
			if i+1 >= len(args) {
				return fmt.Errorf("--from requires a path")
			}
			if fromSet {
				return fmt.Errorf("--from may be specified only once")
			}
			i++
			from = args[i]
			fromSet = true
		case strings.HasPrefix(arg, "--from="):
			if fromSet {
				return fmt.Errorf("--from may be specified only once")
			}
			from = strings.TrimPrefix(arg, "--from=")
			fromSet = true
		case strings.HasPrefix(arg, "-"):
			return fmt.Errorf("unknown flag %q", arg)
		default:
			positional = append(positional, arg)
		}
	}

	if len(positional) != 1 {
		return fmt.Errorf("patch-dotenv requires exactly one destination path")
	}
	destination := positional[0]
	if !fromSet {
		path, err := binaryDotEnvPath()
		if err != nil {
			return err
		}
		from = path
	}
	if from == "" {
		return fmt.Errorf("--from must not be empty")
	}

	sourceInfo, err := os.Stat(from)
	if err != nil {
		return fmt.Errorf("read source dotenv: %w", err)
	}
	if destinationInfo, err := os.Stat(destination); err == nil && os.SameFile(sourceInfo, destinationInfo) {
		return fmt.Errorf("source and destination dotenv are the same file")
	}

	if err := dotenv.Append(destination, from); err != nil {
		return fmt.Errorf("patch dotenv: %w", err)
	}
	return nil
}

func binaryDotEnvPath() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate executable: %w", err)
	}
	return dotEnvPath(executable), nil
}

func dotEnvPath(executable string) string {
	return filepath.Join(filepath.Dir(executable), ".env")
}
