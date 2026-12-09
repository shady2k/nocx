// Command manifest-sign produces and verifies detached signatures over the
// exact bytes of manifest.json. The signature file is standard base64 with a
// trailing newline. The default Ed25519 algorithm signs nocx releases, while
// -alg mldsa65 signs panel components with their manifest signing context.
//
// Usage:
//
//	manifest-sign -keygen
//	manifest-sign -in manifest.json -out manifest.json.sig
//	manifest-sign -verify -in manifest.json -sig manifest.json.sig
//	manifest-sign -alg mldsa65 -keygen
//
// Sign mode reads the base64-encoded 32-byte seed from RELEASE_SIGNING_KEY.
// Verify mode uses the selected keyring compiled into this binary so release
// automation can check that its signing secret matches a shipped public key.
package main

import (
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"encoding/base64"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/shady2k/nocx/internal/update"
)

const seedEnv = "RELEASE_SIGNING_KEY"

func main() {
	algorithm := flag.String("alg", "ed25519", "signature algorithm: ed25519 or mldsa65")
	keygen := flag.Bool("keygen", false, "generate a keypair and print the seed and public key")
	verifyMode := flag.Bool("verify", false, "verify -sig against -in using the selected compiled-in keyring")
	in := flag.String("in", "", "path to the manifest to sign or verify")
	out := flag.String("out", "", "path to write the base64 signature to (default stdout)")
	sig := flag.String("sig", "", "path to the detached signature to verify")
	flag.Parse()

	if err := run(*algorithm, *keygen, *verifyMode, *in, *out, *sig); err != nil {
		fmt.Fprintln(os.Stderr, "manifest-sign:", err)
		os.Exit(1)
	}
}

func run(name string, keygen, verifyMode bool, in, out, sig string) error {
	var algorithm update.SignatureAlgorithm
	switch name {
	case string(update.Ed25519):
		algorithm = update.Ed25519
	case "mldsa65":
		algorithm = update.MLDSA65
	default:
		return fmt.Errorf("unknown signature algorithm %q", name)
	}
	if keygen {
		return generate(algorithm)
	}
	if verifyMode {
		if in == "" || sig == "" {
			return fmt.Errorf("-in and -sig are both required in verify mode")
		}
		keyring := update.ReleaseKeyring
		if algorithm == update.MLDSA65 {
			keyring = update.ComponentKeyring
		}
		keys, err := keyring()
		if err != nil {
			return fmt.Errorf("compiled-in keyring: %w", err)
		}
		if err := verify(in, sig, keys); err != nil {
			return fmt.Errorf("verify with the %s keyring: %w", algorithm, err)
		}
		return nil
	}
	if in == "" {
		return fmt.Errorf("-in is required in sign mode")
	}
	return sign(algorithm, in, out)
}

// verify checks the detached signature against the keyring of the build
// being published. This catches a signing secret and shipped keyring drifting
// apart before users receive an update they cannot verify (nocx-1d54).
func verify(in, sigPath string, keyring []update.ManifestKey) error {
	body, err := os.ReadFile(in) //nolint:gosec // in is an explicit CLI argument: the manifest path
	if err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}
	raw, err := os.ReadFile(sigPath) //nolint:gosec // sigPath is an explicit CLI argument
	if err != nil {
		return fmt.Errorf("read signature: %w", err)
	}
	if err := update.VerifyManifestSignature(body, string(raw), keyring); err != nil {
		return fmt.Errorf("verify against the compiled-in keyring configured for %s: %w", seedEnv, err)
	}
	return nil
}

// generate prints a fresh keypair. The seed goes into the RELEASE_SIGNING_KEY
// secret; the public key goes into the compiled keyring.
func generate(algorithm update.SignatureAlgorithm) error {
	var seed, public []byte
	if algorithm == update.MLDSA65 {
		key, err := mldsa.GenerateKey(mldsa.MLDSA65())
		if err != nil {
			return fmt.Errorf("generate key: %w", err)
		}
		seed, public = key.Bytes(), key.PublicKey().Bytes()
	} else {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return fmt.Errorf("generate key: %w", err)
		}
		seed, public = key.Seed(), pub
	}
	enc := base64.StdEncoding
	fmt.Printf("seed (RELEASE_SIGNING_KEY secret): %s\n", enc.EncodeToString(seed))
	fmt.Printf("public key (add to keyring):       %s\n", enc.EncodeToString(public))
	return nil
}

// sign signs the manifest bytes with the seed from the environment and writes a
// base64 detached signature.
func sign(algorithm update.SignatureAlgorithm, in, out string) error {
	raw := strings.TrimSpace(os.Getenv(seedEnv))
	if raw == "" {
		return fmt.Errorf("%s is empty; export the base64 seed before signing", seedEnv)
	}
	seed, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return fmt.Errorf("decode %s: %w", seedEnv, err)
	}
	seedSize := ed25519.SeedSize
	if algorithm == update.MLDSA65 {
		seedSize = mldsa.PrivateKeySize
	}
	if len(seed) != seedSize {
		return fmt.Errorf("%s decodes to %d bytes, want %d", seedEnv, len(seed), seedSize)
	}

	msg, err := os.ReadFile(in) //nolint:gosec // in is an explicit CLI argument: the manifest path
	if err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}
	var signature []byte
	if algorithm == update.MLDSA65 {
		key, keyErr := mldsa.NewPrivateKey(mldsa.MLDSA65(), seed)
		if keyErr != nil {
			return fmt.Errorf("load ML-DSA-65 signing key: %w", keyErr)
		}
		signature, err = key.Sign(nil, msg, &mldsa.Options{Context: update.ComponentManifestContext})
		if err != nil {
			return fmt.Errorf("sign component manifest: %w", err)
		}
	} else {
		signature = ed25519.Sign(ed25519.NewKeyFromSeed(seed), msg)
	}
	sig := base64.StdEncoding.EncodeToString(signature) + "\n"

	if out == "" {
		fmt.Print(sig)
		return nil
	}
	if err := os.WriteFile(out, []byte(sig), 0o600); err != nil {
		return fmt.Errorf("write signature: %w", err)
	}
	return nil
}
