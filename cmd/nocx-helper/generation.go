package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/version"
)

func serveRelease(command string, args []string) (version.BuildIdentity, error) {
	var release version.BuildIdentity
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	if command == endpoint.PrepareRollbackCommand {
		flags.Usage = func() {
			_, _ = io.WriteString(flags.Output(), "Usage: nocx-helper prepare-rollback\n"+
				"Start a previously selected helper for rollback readiness without publishing it.\n")
		}
	} else {
		flags.StringVar(&release.Commit, "release-commit", "", "commit of the release supplying this helper")
		flags.StringVar(&release.BuiltAt, "release-built-at", "", "UTC build time of that release (RFC 3339)")
	}
	if err := flags.Parse(args); err != nil {
		return version.BuildIdentity{}, err
	}
	if flags.NArg() != 0 {
		return version.BuildIdentity{}, fmt.Errorf("%s accepts no positional arguments", command)
	}
	if release == (version.BuildIdentity{}) {
		return release, nil
	}
	instant, err := time.Parse(time.RFC3339, release.BuiltAt)
	if err != nil || release.Commit == "" {
		return version.BuildIdentity{}, errors.New("serve requires both the release commit and a valid release build time")
	}
	release.BuiltAt = instant.UTC().Format(time.RFC3339Nano)
	return release, nil
}

func printCurrentGeneration(ctx context.Context, dir string, out io.Writer) error {
	admission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		return err
	}
	selection, err := admission.Current(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(selection)
}

func resolveSpawnGeneration(ctx context.Context, dir, exe string, generation proto.GenerationID, ssh bool, in io.Reader, out io.Writer) error {
	var release version.BuildIdentity
	decoder := json.NewDecoder(io.LimitReader(in, 1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&release); err != nil {
		return fmt.Errorf("read supplying release: %w", err)
	}
	if release != (version.BuildIdentity{}) {
		instant, err := time.Parse(time.RFC3339, release.BuiltAt)
		if err != nil || release.Commit == "" {
			return errors.New("resolve-spawn requires a valid supplying release")
		}
		release.BuiltAt = instant.UTC().Format(time.RFC3339Nano)
	}
	admission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		return err
	}
	selected, err := admission.ResolveSpawn(ctx, endpoint.GenerationSelection{Generation: generation, Release: release, SSH: ssh})
	if err != nil {
		return err
	}
	if selected.Generation == generation {
		peer, openErr := helperlocal.Open(ctx, helperlocal.Config{Dir: dir, Generation: generation, Binary: exe, Release: release})
		if openErr == nil {
			defer func() { _ = peer.Close() }()
			openErr = admission.RefreshRelease(ctx, generation, release)
		}
		if openErr != nil {
			// A failed candidate cannot displace a previously selected owner.
			current, readErr := admission.Current(ctx)
			if readErr != nil || current.Generation == generation {
				return errors.Join(openErr, readErr)
			}
		}
	}
	return printCurrentGeneration(ctx, dir, out)
}
