package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"

	"github.com/geektr-cloud/db-init/internal/dotenv"
	"github.com/geektr-cloud/db-init/internal/initialize"
	"github.com/geektr-cloud/db-init/internal/render"
)

const (
	dotEnvMode    fs.FileMode = 0o444
	scriptEnvMode fs.FileMode = 0o444
	dbenvMode     fs.FileMode = 0o555
)

func run(ctx context.Context, args, environ []string, dbenv []byte) error {
	cfg, err := parseConfig(args, environ)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(os.Stdout, usageText())
		return nil
	}
	if err != nil {
		return err
	}
	if cfg.useEnvTool && len(dbenv) == 0 {
		return fmt.Errorf("dbenv binary is not embedded; build with -tags embed_dbenv")
	}

	requirement, err := render.Analyze(cfg.templates)
	if err != nil {
		return err
	}
	defaultDBURL := len(cfg.templates) == 0
	if defaultDBURL {
		requirement.ReadWrite = true
	}

	result, err := initialize.Run(ctx, initialize.Config{
		Upstream:           cfg.upstream,
		ExpectedVersions:   cfg.expectedVersions,
		ExpectedExtensions: cfg.expectedExtensions,
		WaitPeriod:         cfg.waitPeriod,
		WaitTimeout:        cfg.waitTimeout,
		Database:           cfg.database,
		Username:           cfg.username,
		ROUsername:         cfg.roUsername,
		NeedReadWrite:      requirement.ReadWrite,
		NeedReadOnly:       requirement.ReadOnly,
	})
	if err != nil {
		return err
	}

	values := render.Values{
		UserName:   result.UserName,
		Password:   result.Password,
		RoUser:     result.RoUser,
		RoPassword: result.RoPassword,
		Host:       result.Host,
		Port:       result.Port,
		Database:   result.Database,
	}

	var assignments []render.Assignment
	if defaultDBURL {
		assignments = []render.Assignment{{Name: "DB_URL", Value: render.DBURL(values)}}
	} else {
		assignments, err = render.Render(cfg.templates, values)
		if err != nil {
			return err
		}
	}

	files, err := buildFiles(cfg, assignments, dbenv)
	if err != nil {
		return err
	}
	return render.WriteBundle(cfg.outputDir, files)
}

func buildFiles(cfg config, assignments []render.Assignment, dbenv []byte) ([]render.File, error) {
	if cfg.useEnvTool && len(dbenv) == 0 {
		return nil, fmt.Errorf("dbenv binary is not embedded; build with -tags embed_dbenv")
	}

	dotenvAssignments := make([]dotenv.Assignment, len(assignments))
	for i, assignment := range assignments {
		dotenvAssignments[i] = dotenv.Assignment{Key: assignment.Name, Value: assignment.Value}
	}

	var files []render.File
	if cfg.useDotEnv {
		data, err := dotenv.Format(dotenvAssignments)
		if err != nil {
			return nil, err
		}
		files = append(files, render.File{Name: ".env", Data: data, Mode: dotEnvMode})
	}
	if cfg.useScriptEnv {
		data, err := dotenv.FormatPOSIX(dotenvAssignments)
		if err != nil {
			return nil, err
		}
		files = append(files, render.File{Name: "env", Data: data, Mode: scriptEnvMode})
	}
	if cfg.useEnvTool {
		files = append(files, render.File{Name: "dbenv", Data: dbenv, Mode: dbenvMode})
	}
	return files, nil
}
