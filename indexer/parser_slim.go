//go:build slim

package indexer

import (
	"github.com/spawn08/chronos-code/indexer/extract/packs"
	"github.com/spawn08/chronos-code/indexer/facts"
)

// Do not reuse this index as full syntax evidence if the user switches builds.
const parserProfile = "-slim"

type packExtractor struct{}

func newPackExtractor() *packExtractor { return &packExtractor{} }

// Keep file and language evidence. Explicitly mark missing syntax evidence,
// just like a grammar that failed to load in the standard parser runtime.
func (*packExtractor) Extract(f *facts.File, pk *packs.Pack, _ []byte) {
	if pk.Query != "" {
		f.ParseErr = "syntax parser not included in slim build"
	}
}
