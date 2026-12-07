package crypt

import (
	"errors"
	"os"
	"os/exec"
	"testing"
)

const fipsOnlyChild = "PDF_CRYPT_FIPS_ONLY_CHILD"

// TestFIPSOnlyRefusesMD5Handlers runs itself again under
// GODEBUG=fips140=only, where crypto/md5 and crypto/rc4 panic, and checks
// that the RC4 and AES-128 handlers return ErrFIPSUnsupported instead.
func TestFIPSOnlyRefusesMD5Handlers(t *testing.T) {
	if os.Getenv(fipsOnlyChild) == "" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestFIPSOnlyRefusesMD5Handlers$") //nolint:gosec // re-runs this test binary
		cmd.Env = append(os.Environ(), "GODEBUG=fips140=only", fipsOnlyChild+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("under GODEBUG=fips140=only: %v\n%s", err, out)
		}
		return
	}
	blank := make([]byte, 32)
	for _, c := range []Config{
		{Filter: "Standard", V: 1, R: 2, Length: 40, O: blank, U: blank, ID: testID},
		{Filter: "Standard", V: 2, R: 3, Length: 128, O: blank, U: blank, ID: testID},
		{
			Filter: "Standard", V: 4, R: 4, Length: 128, O: blank, U: blank, ID: testID,
			StmF: "StdCF", StrF: "StdCF", CF: map[string]Filter{"StdCF": {CFM: "AESV2", Length: 16}},
		},
	} {
		if _, err := NewWithPassword(c, []byte("secret")); !errors.Is(err, ErrFIPSUnsupported) {
			t.Errorf("V=%d R=%d: err = %v, want ErrFIPSUnsupported", c.V, c.R, err)
		}
	}
	identity := Config{Filter: "Standard", V: 4, R: 4, Length: 128, O: blank, U: blank, ID: testID, StmF: "Identity", StrF: "Identity"}
	d, err := New(identity)
	if err != nil {
		t.Fatalf("identity crypt filters: %v", err)
	}
	if got := d.DecryptString(1, 0, []byte("plain")); string(got) != "plain" {
		t.Errorf("identity string = %q", got)
	}
}
