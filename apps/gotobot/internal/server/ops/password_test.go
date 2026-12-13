package ops

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestClassifyPasswordHash(t *testing.T) {
	cases := []struct {
		name   string
		stored string
		want   PasswordHashKind
	}{
		{"empty disables login", "", PasswordHashNone},
		{"whitespace only", "   ", PasswordHashNone},
		{"argon2id phc", "$argon2id$v=19$m=19456,t=2,p=1$c2FsdHNhbHRzYWx0$h1h2h3h4", PasswordHashArgon2id},
		{"bcrypt 2a", "$2a$10$abcdefghijklmnopqrstuvwxyz0123456789012345678901234567", PasswordHashBcrypt},
		{"bcrypt 2b", "$2b$10$abcdefghijklmnopqrstuvwxyz0123456789012345678901234567", PasswordHashBcrypt},
		{"bcrypt 2y", "$2y$10$abcdefghijklmnopqrstuvwxyz0123456789012345678901234567", PasswordHashBcrypt},
		{"legacy sha256 hex", strings.Repeat("ab", 32), PasswordHashLegacySHA256},
		{"plaintext is not a hash", "hunter2", PasswordHashUnknown},
		{"argon2i is not accepted", "$argon2i$v=19$m=19456,t=2,p=1$c2FsdA$a2V5", PasswordHashUnknown},
		{"hex of the wrong length", strings.Repeat("ab", 20), PasswordHashUnknown},
		{"non-hex of sha256 length", strings.Repeat("zz", 32), PasswordHashUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyPasswordHash(tc.stored); got != tc.want {
				t.Fatalf("ClassifyPasswordHash(%q) = %q, want %q", tc.stored, got, tc.want)
			}
		})
	}
}

func TestHashPasswordProducesArgon2idThatVerifies(t *testing.T) {
	encoded, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if ClassifyPasswordHash(encoded) != PasswordHashArgon2id {
		t.Fatalf("HashPassword produced %q, which is not an argon2id hash", encoded)
	}
	if strings.Contains(encoded, "correct horse battery staple") {
		t.Fatal("the encoded hash contains the plaintext password")
	}
	if !VerifyPassword(encoded, "correct horse battery staple") {
		t.Fatal("VerifyPassword rejected the password the hash was generated from")
	}
	if VerifyPassword(encoded, "correct horse battery stapl") {
		t.Fatal("VerifyPassword accepted a wrong password")
	}
	if err := ValidatePasswordHash(encoded); err != nil {
		t.Fatalf("ValidatePasswordHash rejected a generated hash: %v", err)
	}
}

func TestHashPasswordUsesAFreshSaltEachTime(t *testing.T) {
	first, err := HashPassword("same-password")
	if err != nil {
		t.Fatalf("first HashPassword: %v", err)
	}
	second, err := HashPassword("same-password")
	if err != nil {
		t.Fatalf("second HashPassword: %v", err)
	}
	// An unsalted digest would be identical for the same password; the legacy
	// SHA-256 field has exactly that weakness, which is why it is deprecated.
	if first == second {
		t.Fatal("two hashes of the same password are identical, so the salt is not random")
	}
	if !VerifyPassword(first, "same-password") || !VerifyPassword(second, "same-password") {
		t.Fatal("one of the salted hashes does not verify")
	}
}

// TestHashPasswordMeetsTheConfiguredCostBaseline pins the generation cost to at
// least the OWASP Argon2id minimum. Lowering it silently would make offline
// cracking cheap again.
func TestHashPasswordMeetsTheConfiguredCostBaseline(t *testing.T) {
	encoded, err := HashPassword("baseline")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	params, err := parseArgon2id(encoded)
	if err != nil {
		t.Fatalf("parseArgon2id: %v", err)
	}
	if params.memory < 19456 {
		t.Fatalf("argon2id memory = %d KiB, want at least 19456", params.memory)
	}
	if params.iterations < 2 {
		t.Fatalf("argon2id iterations = %d, want at least 2", params.iterations)
	}
	if params.parallelism < 1 {
		t.Fatalf("argon2id parallelism = %d, want at least 1", params.parallelism)
	}
}

func TestHashPasswordRejectsAnEmptyPassword(t *testing.T) {
	if _, err := HashPassword(""); err == nil {
		t.Fatal("HashPassword accepted an empty password")
	}
}

func TestVerifyPasswordAcceptsBcrypt(t *testing.T) {
	encoded, err := bcrypt.GenerateFromPassword([]byte("bcrypt-secret"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt.GenerateFromPassword: %v", err)
	}
	stored := string(encoded)
	if ClassifyPasswordHash(stored) != PasswordHashBcrypt {
		t.Fatalf("generated bcrypt hash classified as %q", ClassifyPasswordHash(stored))
	}
	if err := ValidatePasswordHash(stored); err != nil {
		t.Fatalf("ValidatePasswordHash rejected bcrypt: %v", err)
	}
	if !VerifyPassword(stored, "bcrypt-secret") {
		t.Fatal("VerifyPassword rejected the bcrypt password")
	}
	if VerifyPassword(stored, "bcrypt-secret ") {
		t.Fatal("VerifyPassword accepted a wrong bcrypt password")
	}
}

// TestVerifyPasswordStillAcceptsLegacySHA256 documents the compatibility path:
// an existing ops_password_sha256 keeps working across the upgrade, so the
// migration cannot lock an operator out of the panel.
func TestVerifyPasswordStillAcceptsLegacySHA256(t *testing.T) {
	sum := sha256.Sum256([]byte("legacy-pass"))
	stored := hex.EncodeToString(sum[:])

	if ClassifyPasswordHash(stored) != PasswordHashLegacySHA256 {
		t.Fatalf("a sha256 hex digest classified as %q", ClassifyPasswordHash(stored))
	}
	if err := ValidatePasswordHash(stored); err != nil {
		t.Fatalf("ValidatePasswordHash rejected the legacy format: %v", err)
	}
	if !VerifyPassword(stored, "legacy-pass") {
		t.Fatal("VerifyPassword rejected the legacy sha256 password")
	}
	if VerifyPassword(stored, "legacy-pass ") {
		t.Fatal("VerifyPassword accepted a wrong password against a legacy hash")
	}
	// Operators paste uppercase hex; the comparison must not be case-sensitive.
	if !VerifyPassword(strings.ToUpper(stored), "legacy-pass") {
		t.Fatal("VerifyPassword rejected an uppercase legacy digest")
	}
}

// TestHashPasswordNeverProducesTheLegacyFormat guards the migration direction:
// the generator only emits the new format.
func TestHashPasswordNeverProducesTheLegacyFormat(t *testing.T) {
	encoded, err := HashPassword("some-password")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if ClassifyPasswordHash(encoded) == PasswordHashLegacySHA256 {
		t.Fatal("HashPassword produced a bare sha256 digest")
	}
	if len(encoded) == legacySHA256HexLength {
		t.Fatalf("HashPassword produced a %d character value, which is the legacy shape", len(encoded))
	}
}

// TestVerifyPasswordFailsClosed is the security-critical table: nothing that is
// not a supported hash may ever verify, including a plaintext password that an
// operator mistakenly pasted into the config.
func TestVerifyPasswordFailsClosed(t *testing.T) {
	cases := []struct {
		name   string
		stored string
	}{
		{"empty", ""},
		{"whitespace", "   "},
		{"plaintext in the hash field", "hunter2"},
		{"truncated argon2id", "$argon2id$v=19$m=19456,t=2,p=1$c2FsdA"},
		{"argon2id with a non-numeric parameter", "$argon2id$v=19$m=abc,t=2,p=1$c2FsdHNhbHQ$a2V5a2V5a2V5a2V5a2V5a2V5"},
		{"argon2id with an unknown parameter", "$argon2id$v=19$m=19456,t=2,p=1,x=9$c2FsdHNhbHQ$a2V5a2V5a2V5a2V5a2V5a2V5"},
		{"argon2id with a bad base64 salt", "$argon2id$v=19$m=19456,t=2,p=1$!!!!$a2V5a2V5a2V5a2V5a2V5a2V5"},
		{"bcrypt-shaped garbage", "$2b$not-really-a-bcrypt-hash"},
		{"unrelated algorithm", "$sha256$abc$def"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if VerifyPassword(tc.stored, "hunter2") {
				t.Fatalf("VerifyPassword accepted plaintext against %q", tc.stored)
			}
			if VerifyPassword(tc.stored, "") {
				t.Fatalf("VerifyPassword accepted an empty password against %q", tc.stored)
			}
		})
	}
}

// TestParseArgon2idRejectsOutOfRangeParameters covers the guard that keeps a
// malformed configured hash from making a login request allocate unbounded
// memory or panic inside argon2.
func TestParseArgon2idRejectsOutOfRangeParameters(t *testing.T) {
	const salt = "c2FsdHNhbHRzYWx0"
	const key = "a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5"
	cases := []struct {
		name    string
		encoded string
	}{
		{"memory above the cap", "$argon2id$v=19$m=4294967295,t=2,p=1$" + salt + "$" + key},
		{"memory below the floor", "$argon2id$v=19$m=1024,t=2,p=1$" + salt + "$" + key},
		{"iterations above the cap", "$argon2id$v=19$m=19456,t=99,p=1$" + salt + "$" + key},
		{"zero iterations", "$argon2id$v=19$m=19456,t=0,p=1$" + salt + "$" + key},
		{"zero parallelism", "$argon2id$v=19$m=19456,t=2,p=0$" + salt + "$" + key},
		{"parallelism above the cap", "$argon2id$v=19$m=19456,t=2,p=64$" + salt + "$" + key},
		{"unsupported version", "$argon2id$v=16$m=19456,t=2,p=1$" + salt + "$" + key},
		{"short salt", "$argon2id$v=19$m=19456,t=2,p=1$YWJj$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5"},
		{"short key", "$argon2id$v=19$m=19456,t=2,p=1$" + salt + "$YWJj"},
		{"wrong algorithm name", "$argon2d$v=19$m=19456,t=2,p=1$" + salt + "$" + key},
		{"missing fields", "$argon2id$v=19$m=19456,t=2,p=1$" + salt},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseArgon2id(tc.encoded); err == nil {
				t.Fatalf("parseArgon2id accepted %q", tc.encoded)
			}
			// The public entry points must stay safe as well.
			if VerifyPassword(tc.encoded, "anything") {
				t.Fatal("VerifyPassword accepted an out-of-range hash")
			}
			if err := ValidatePasswordHash(tc.encoded); err == nil {
				t.Fatal("ValidatePasswordHash accepted an out-of-range hash")
			}
		})
	}
}

// TestParseArgon2idRejectsWrappingAndOversizedParameters is the resource-limit
// guard. The PHC memory parameter is a KiB count, so the bound must be compared
// as a uint64 before any narrowing: 4294986752 wraps to 19456 as a uint32 and
// would otherwise be accepted as a perfectly ordinary cost, and 4294967298
// wraps to 2 iterations the same way.
//
// Every case must be rejected by the parser itself, before argon2.IDKey is
// reached, so a hostile hash string cannot make a login request allocate.
func TestParseArgon2idRejectsWrappingAndOversizedParameters(t *testing.T) {
	const salt = "c2FsdHNhbHRzYWx0"
	const key = "a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5"
	cases := []struct {
		name    string
		encoded string
	}{
		{"memory just above the cap", "$argon2id$v=19$m=262145,t=2,p=1$" + salt + "$" + key},
		{"memory that wraps to a legal value as uint32", "$argon2id$v=19$m=4294986752,t=2,p=1$" + salt + "$" + key},
		{"iterations that wrap to a legal value as uint32", "$argon2id$v=19$m=19456,t=4294967298,p=1$" + salt + "$" + key},
		{"memory far above any sane cost", "$argon2id$v=19$m=1099511627776,t=2,p=1$" + salt + "$" + key},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseArgon2id(tc.encoded); err == nil {
				t.Fatalf("parseArgon2id accepted %q", tc.encoded)
			}
			if err := ValidatePasswordHash(tc.encoded); err == nil {
				t.Fatal("ValidatePasswordHash accepted an oversized argon2id cost")
			}
		})
	}
}

// TestArgon2idMemoryCapIsExpressedInKiB pins the unit of the bound. The PHC
// parameter counts KiB, so a cap written as 1<<30 would permit a terabyte of
// allocation per login attempt.
func TestArgon2idMemoryCapIsExpressedInKiB(t *testing.T) {
	if argon2idMaxMemory != 256*1024 {
		t.Fatalf("argon2idMaxMemory = %d, want %d KiB", argon2idMaxMemory, 256*1024)
	}
	if argon2idMemory > argon2idMaxMemory {
		t.Fatalf("the generation cost %d KiB is above the parser cap %d KiB", argon2idMemory, argon2idMaxMemory)
	}
}

func TestValidatePasswordHash(t *testing.T) {
	if err := ValidatePasswordHash(""); err != nil {
		t.Fatalf("an empty hash means login is disabled, not invalid: %v", err)
	}
	if err := ValidatePasswordHash(strings.Repeat("ab", 32)); err != nil {
		t.Fatalf("the legacy sha256 format must stay accepted: %v", err)
	}
	if err := ValidatePasswordHash("hunter2"); err == nil {
		t.Fatal("ValidatePasswordHash accepted a plaintext password")
	}
	if err := ValidatePasswordHash("$2b$not-really-a-bcrypt-hash"); err == nil {
		t.Fatal("ValidatePasswordHash accepted a malformed bcrypt hash")
	}
}
