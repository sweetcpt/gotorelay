package ops

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
)

// Password hashing for the operations panel.
//
// New deployments must configure ops_password_hash, which holds either an
// Argon2id PHC string (preferred) or a bcrypt hash. A bare SHA-256 digest is
// not a password hash: it is unsalted, uniterated and cheap to brute-force, so
// this package never produces one. The legacy ops_password_sha256 field is
// still accepted at startup so an existing deployment keeps working across the
// upgrade, but it is read-only compatibility, never a target format.

const (
	// Argon2id parameters used when generating a new hash. They follow the
	// OWASP recommendation (19 MiB, 2 iterations, 1 lane), which stays
	// affordable for a single admin login on a small VPS while being orders of
	// magnitude more expensive to brute-force than a bare SHA-256.
	argon2idMemory      = 19456
	argon2idIterations  = 2
	argon2idParallelism = 1
	argon2idSaltLength  = 16
	argon2idKeyLength   = 32

	// Bounds applied when reading parameters back out of a configured hash.
	// A configured value is not attacker-controlled, but a typo must not make a
	// login request allocate an unbounded amount of memory.
	//
	// The PHC "m" parameter counts KiB, so these bounds are KiB too: 256*1024
	// is 256 MiB, which is 13 times the generation cost below. Writing the cap
	// as 1<<30 would read as "1 GiB" but actually permit a terabyte.
	argon2idMinMemory      = 8 << 10
	argon2idMaxMemory      = 256 * 1024
	argon2idMaxIterations  = 10
	argon2idMaxParallelism = 16
	argon2idMinSaltLength  = 8
	argon2idMaxSaltLength  = 64
	argon2idMinKeyLength   = 16
	argon2idMaxKeyLength   = 64

	legacySHA256HexLength = 64
)

// PasswordHashKind identifies the storage format of a configured password hash.
type PasswordHashKind string

const (
	// PasswordHashNone means no credential is configured and login is disabled.
	PasswordHashNone PasswordHashKind = "none"
	// PasswordHashArgon2id is the preferred format.
	PasswordHashArgon2id PasswordHashKind = "argon2id"
	// PasswordHashBcrypt is an accepted alternative format.
	PasswordHashBcrypt PasswordHashKind = "bcrypt"
	// PasswordHashLegacySHA256 is the deprecated ops_password_sha256 format.
	PasswordHashLegacySHA256 PasswordHashKind = "sha256"
	// PasswordHashUnknown is a value this build cannot verify. Login stays
	// enabled but can never succeed, so an unrecognised value fails closed
	// instead of silently opening the panel.
	PasswordHashUnknown PasswordHashKind = "unknown"
)

// ClassifyPasswordHash reports which format a configured hash uses.
func ClassifyPasswordHash(stored string) PasswordHashKind {
	stored = strings.TrimSpace(stored)
	switch {
	case stored == "":
		return PasswordHashNone
	case strings.HasPrefix(stored, "$argon2id$"):
		return PasswordHashArgon2id
	case strings.HasPrefix(stored, "$2a$"), strings.HasPrefix(stored, "$2b$"), strings.HasPrefix(stored, "$2y$"):
		return PasswordHashBcrypt
	case isLegacySHA256(stored):
		return PasswordHashLegacySHA256
	default:
		return PasswordHashUnknown
	}
}

func isLegacySHA256(value string) bool {
	if len(value) != legacySHA256HexLength {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// HashPassword returns a new Argon2id PHC string for plaintext. This is the
// only hash format the project produces; the plaintext is never stored.
func HashPassword(plaintext string) (string, error) {
	if plaintext == "" {
		return "", errors.New("password must not be empty")
	}
	salt := make([]byte, argon2idSaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(plaintext), salt, argon2idIterations, argon2idMemory, argon2idParallelism, argon2idKeyLength)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		argon2idMemory,
		argon2idIterations,
		argon2idParallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// VerifyPassword checks a submitted plaintext against a configured hash.
//
// An empty, malformed or unrecognised hash always returns false: a
// misconfigured credential must lock the panel, not open it.
func VerifyPassword(stored, plaintext string) bool {
	switch ClassifyPasswordHash(stored) {
	case PasswordHashArgon2id:
		return verifyArgon2id(strings.TrimSpace(stored), plaintext)
	case PasswordHashBcrypt:
		return bcrypt.CompareHashAndPassword([]byte(strings.TrimSpace(stored)), []byte(plaintext)) == nil
	case PasswordHashLegacySHA256:
		sum := sha256.Sum256([]byte(plaintext))
		return subtle.ConstantTimeCompare(
			[]byte(hex.EncodeToString(sum[:])),
			[]byte(strings.ToLower(strings.TrimSpace(stored))),
		) == 1
	default:
		return false
	}
}

// ValidatePasswordHash reports whether a configured value can be used for
// login. It is meant for startup checks so a broken hash is reported once,
// with no hash value in the message, instead of on every login attempt.
func ValidatePasswordHash(stored string) error {
	switch ClassifyPasswordHash(stored) {
	case PasswordHashNone:
		return nil
	case PasswordHashArgon2id:
		_, err := parseArgon2id(strings.TrimSpace(stored))
		return err
	case PasswordHashBcrypt:
		if _, err := bcrypt.Cost([]byte(strings.TrimSpace(stored))); err != nil {
			return fmt.Errorf("configured bcrypt hash is unusable: %w", err)
		}
		return nil
	case PasswordHashLegacySHA256:
		return nil
	default:
		return errors.New("configured password hash is not an argon2id, bcrypt or sha256 value")
	}
}

type argon2idParams struct {
	memory      uint32
	iterations  uint32
	parallelism uint8
	salt        []byte
	key         []byte
}

// parseArgon2id decodes a PHC-formatted Argon2id string:
//
//	$argon2id$v=19$m=19456,t=2,p=1$<base64 salt>$<base64 key>
//
// The decoded parameters are range-checked before use, because argon2.IDKey
// panics on an impossible configuration and allocates memory proportional to
// the configured cost.
func parseArgon2id(encoded string) (argon2idParams, error) {
	// strings.Split yields an empty first field because the string starts
	// with the "$" separator.
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return argon2idParams{}, errors.New("configured hash is not a well-formed argon2id PHC string")
	}
	if parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return argon2idParams{}, fmt.Errorf("configured argon2id version %q is not supported", parts[2])
	}

	var params argon2idParams
	for _, field := range strings.Split(parts[3], ",") {
		name, value, ok := strings.Cut(field, "=")
		if !ok {
			return argon2idParams{}, fmt.Errorf("malformed argon2id parameter %q", field)
		}
		parsed, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return argon2idParams{}, fmt.Errorf("malformed argon2id parameter %q", field)
		}
		// Range-check in uint64 and only then narrow. Casting first would let a
		// value such as m=4294986752 wrap to 19456 and pass the check as an
		// ordinary cost, which is exactly the input the bound exists to reject.
		switch name {
		case "m":
			if parsed < argon2idMinMemory || parsed > argon2idMaxMemory {
				return argon2idParams{}, fmt.Errorf("argon2id memory %d is outside the accepted range", parsed)
			}
			params.memory = uint32(parsed)
		case "t":
			if parsed == 0 || parsed > argon2idMaxIterations {
				return argon2idParams{}, fmt.Errorf("argon2id iterations %d is outside the accepted range", parsed)
			}
			params.iterations = uint32(parsed)
		case "p":
			if parsed == 0 || parsed > argon2idMaxParallelism {
				return argon2idParams{}, fmt.Errorf("argon2id parallelism %d is outside the accepted range", parsed)
			}
			params.parallelism = uint8(parsed)
		default:
			return argon2idParams{}, fmt.Errorf("unknown argon2id parameter %q", name)
		}
	}
	// A parameter that was never supplied keeps its zero value, so these checks
	// still catch a hash that omits m or t entirely.
	if params.memory < argon2idMinMemory || params.memory > argon2idMaxMemory {
		return argon2idParams{}, fmt.Errorf("argon2id memory %d is outside the accepted range", params.memory)
	}
	if params.iterations == 0 || params.iterations > argon2idMaxIterations {
		return argon2idParams{}, fmt.Errorf("argon2id iterations %d is outside the accepted range", params.iterations)
	}
	if params.parallelism == 0 {
		return argon2idParams{}, errors.New("argon2id parallelism is missing")
	}
	// argon2.IDKey panics unless memory is at least 8*parallelism. The range
	// checks above already make this unreachable (the memory floor is far above
	// 8*16), but it is kept so relaxing either bound cannot introduce a panic.
	if params.memory < 8*uint32(params.parallelism) {
		return argon2idParams{}, errors.New("argon2id memory is too small for its parallelism")
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return argon2idParams{}, errors.New("argon2id salt is not valid base64")
	}
	if len(salt) < argon2idMinSaltLength || len(salt) > argon2idMaxSaltLength {
		return argon2idParams{}, fmt.Errorf("argon2id salt length %d is outside the accepted range", len(salt))
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return argon2idParams{}, errors.New("argon2id key is not valid base64")
	}
	if len(key) < argon2idMinKeyLength || len(key) > argon2idMaxKeyLength {
		return argon2idParams{}, fmt.Errorf("argon2id key length %d is outside the accepted range", len(key))
	}

	params.salt = salt
	params.key = key
	return params, nil
}

func verifyArgon2id(encoded, plaintext string) bool {
	params, err := parseArgon2id(encoded)
	if err != nil {
		return false
	}
	computed := argon2.IDKey(
		[]byte(plaintext),
		params.salt,
		params.iterations,
		params.memory,
		params.parallelism,
		uint32(len(params.key)),
	)
	return subtle.ConstantTimeCompare(computed, params.key) == 1
}
