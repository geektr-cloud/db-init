// Command dbenv injects the Output Bundle .env into a minimal container.
package main

import (
	"fmt"
	"os"
)

const usage = `usage:
  dbenv patch-dotenv PATH [--from PATH]
  dbenv exec ARGS...

patch-dotenv appends the source dotenv (default: .env next to this executable)
to PATH, creating PATH when necessary.
exec overlays the .env next to this executable on the inherited environment and
replaces the current process with ARGS.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "dbenv:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("missing command\n%s", usage)
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(os.Stdout, usage)
		return nil
	case "patch-dotenv":
		return runPatchDotEnv(args[1:])
	case "exec":
		return runExec(args[1:])
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
}
