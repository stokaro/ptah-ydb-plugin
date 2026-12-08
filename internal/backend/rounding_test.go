package backend_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"google.golang.org/protobuf/testing/protocmp"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-ydb-plugin/internal/backend"
	"github.com/stokaro/ptah-ydb-plugin/internal/testcheck"
)

// TestDescriptionStatesRoundingConditions pins the conditions the engine
// states under engine.rounding (contract 26.5) to a host that lists the
// feature: every kind of change reads the converted value back in the held
// type with IS DISTINCT FROM, so a NULL that YQL's CAST returns for a value
// the new type cannot hold counts as a changed row, and a decimal is read back
// in its own size. The SDK checks the description with the conditions.
func TestDescriptionStatesRoundingConditions(t *testing.T) {
	c := testcheck.New(t)
	roundTrip := "{column} IS DISTINCT FROM CAST(CAST({column} AS {type}) AS {held})"

	listed := provider.NegotiatedDescription(backend.Description(), []string{provider.RoundingFeature})

	c.Assert(provider.ValidateDescription(listed, nil), qt.IsNil)
	c.Assert(listed.GetFeatures(), qt.Contains, provider.RoundingFeature)
	c.Assert(listed.GetEngines()[0].GetFeatures(), qt.Contains, provider.RoundingFeature)
	c.Assert(listed.GetEngines()[0].GetRounding(), qt.CmpEquals(protocmp.Transform()), &protocol.EngineRounding{
		Decimal:   roundTrip,
		Temporal:  roundTrip,
		RoundTrip: roundTrip,
		Domains:   map[string]string{"decimal": "Decimal{args}"},
	})
}

// TestDescriptionLeavesRoundingToAHostThatListsIt is the control: a host that
// does not list engine.rounding, such as one of contract 26.4, receives
// neither the conditions nor the feature, and plans such a change only where
// the request to round was made.
func TestDescriptionLeavesRoundingToAHostThatListsIt(t *testing.T) {
	c := testcheck.New(t)

	unlisted := provider.NegotiatedDescription(backend.Description(), nil)

	c.Assert(provider.ValidateDescription(unlisted, nil), qt.IsNil)
	c.Assert(unlisted.GetEngines()[0].GetRounding(), qt.IsNil)
	c.Assert(unlisted.GetEngines()[0].GetFeatures(), qt.Not(qt.Contains), provider.RoundingFeature)
}
