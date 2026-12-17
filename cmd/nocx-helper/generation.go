package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"time"

	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/version"
)

func serveRelease(args []string) (version.BuildIdentity, error) {
	var release version.BuildIdentity
	flags := flag.NewFlagSet(endpoint.ServeCommand, flag.ContinueOnError)
	flags.StringVar(&release.Commit, "release-commit", "", "commit of the release supplying this helper")
	flags.StringVar(&release.BuiltAt, "release-built-at", "", "UTC build time of that release (RFC 3339)")
	if err := flags.Parse(args); err != nil {
		return version.BuildIdentity{}, err
	}
	if flags.NArg() != 0 {
		return version.BuildIdentity{}, errors.New("serve accepts no positional arguments")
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
