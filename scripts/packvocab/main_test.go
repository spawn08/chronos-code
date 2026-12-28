package main

import (
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/tiktoken-go/tokenizer"
)

// These digests come from the unmodified v0.7.0 dependency. Plain go test
// checks that reference; make test runs the same check on the release overlay.
func TestVocabularyRanks(t *testing.T) {
	const p50k = "961ced30aabf9e315284ba4d26e30749616138ef4a2deaaec35f293306d2cdc6"
	for _, tc := range []struct {
		encoding tokenizer.Encoding
		last     uint
		want     string
	}{
		{tokenizer.O200kBase, 199997, "a0ffb1961d75b94a49a1d841d7084dde9ad3c14c2cdd57e68c56a5aff87ebc2b"},
		{tokenizer.Cl100kBase, 100255, "2f0017a6c1836fdffe2bac48210aad494e304232de8185ee24b860e8fd8fe58d"},
		{tokenizer.P50kBase, 50280, p50k},
		{tokenizer.P50kEdit, 50280, p50k},
		{tokenizer.R50kBase, 50255, "f9e2196459b89e21b6ca1d2c44996e00698e46e8440656f7c6cca5b48d3c8671"},
	} {
		t.Run(string(tc.encoding), func(t *testing.T) {
			c, err := tokenizer.Get(tc.encoding)
			if err != nil {
				t.Fatal(err)
			}
			h := sha256.New()
			for rank := uint(0); rank <= tc.last; rank++ {
				s, err := c.Decode([]uint{rank})
				if rank == 50256 && (tc.encoding == tokenizer.P50kBase || tc.encoding == tokenizer.P50kEdit) {
					if err == nil {
						t.Fatal("reserved rank 50256 has a token")
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				fmt.Fprintf(h, "%d:%q\n", rank, s)
			}
			if got := fmt.Sprintf("%x", h.Sum(nil)); got != tc.want {
				t.Fatalf("token bytes or ranks changed: got %s, want %s", got, tc.want)
			}
		})
	}
}
