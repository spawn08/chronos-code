//go:build !slim

package indexer

import (
	"github.com/spawn08/chronos-code/indexer/extract/generic"
	"github.com/spawn08/chronos-code/indexer/extract/treesitter"
)

const parserProfile = ""

type packExtractor = generic.Extractor

func newPackExtractor() *packExtractor { return generic.New(treesitter.New(treesitter.Options{})) }
