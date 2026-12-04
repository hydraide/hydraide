package chronicler

import (
	"fmt"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure"
	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
)

// Shared test helpers for chronicler tests. Used by tracked tests
// (recovery and load-failure tests) and by local-only stress tests.

func makeTrendizzLikeTreasure(key string, payloadIdx int) treasure.Treasure {
	tr := treasure.New(nil)
	guardID := tr.StartTreasureGuard(false, guard.BodyAuthID)
	tr.BodySetKey(guardID, key)
	// Trendizz DomainStateCatalog has ~16 fields. Use a string content of
	// roughly the same payload size (~150-250 bytes) to match the real
	// per-entry size and therefore the per-block entry count.
	payload := fmt.Sprintf(
		"asn=12345 https=true rawq=false readyq=true crawled=%d indexed=%d "+
			"rejected=false banned=false proxy=false reason=0 "+
			"crc=4283919817 title=test-domain-%d ts=1715238912",
		payloadIdx%2, payloadIdx%3, payloadIdx,
	)
	tr.SetContentString(guardID, payload)
	tr.ReleaseTreasureGuard(guardID)
	return tr
}
