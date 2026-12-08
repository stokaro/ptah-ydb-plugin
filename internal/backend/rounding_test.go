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

// roundTrip is the condition the engine states for every kind of change.
const roundTrip = "{column} IS DISTINCT FROM CAST(CAST({column} AS {type}) AS {held})"

// TestDescriptionStatesRoundingConditions pins the conditions the engine
// states under engine.rounding (contract 26.5), and the readings of its type
// names under engine.rounding-readings (contract 26.6), to a host that lists
// both features: every kind of change reads the converted value back in the
// held type with IS DISTINCT FROM, so a NULL that YQL's CAST returns for a
// value the new type cannot hold counts as a changed row, and a decimal is
// read back in its own size. Each reading is the host's spelling of a type
// that holds the values of the YDB type; the live suite measures each reading
// that changes how the host reads a type change. The SDK checks the
// description with the conditions and the readings.
func TestDescriptionStatesRoundingConditions(t *testing.T) {
	c := testcheck.New(t)

	listed := provider.NegotiatedDescription(backend.Description(), []string{provider.RoundingFeature, provider.RoundingReadingsFeature})

	c.Assert(provider.ValidateDescription(listed, nil), qt.IsNil)
	c.Assert(listed.GetFeatures(), qt.Contains, provider.RoundingFeature)
	c.Assert(listed.GetFeatures(), qt.Contains, provider.RoundingReadingsFeature)
	c.Assert(listed.GetEngines()[0].GetFeatures(), qt.Contains, provider.RoundingFeature)
	c.Assert(listed.GetEngines()[0].GetFeatures(), qt.Contains, provider.RoundingReadingsFeature)
	c.Assert(listed.GetEngines()[0].GetRounding(), qt.CmpEquals(protocmp.Transform()), &protocol.EngineRounding{
		Decimal:   roundTrip,
		Temporal:  roundTrip,
		RoundTrip: roundTrip,
		Domains:   map[string]string{"decimal": "Decimal{args}"},
		Readings: map[string]string{
			"float": "float4", "double": "float8",
			"datetime": "timestamp(0)", "timestamp": "timestamp(6)",
			"datetime64": "datetime64(0)", "timestamp64": "datetime64(6)",
			"interval": "interval day(5) to second(6)", "interval64": "interval day(9) to second(6)",
			"utf8": "text", "string": "bytea",
		},
	})
}

// TestDescriptionLeavesReadingsToAHostThatListsThem: a host that lists
// engine.rounding and not engine.rounding-readings, such as one of contract
// 26.5, receives the conditions without the readings and without the
// feature, and reads each type as it is spelled.
func TestDescriptionLeavesReadingsToAHostThatListsThem(t *testing.T) {
	c := testcheck.New(t)

	listed := provider.NegotiatedDescription(backend.Description(), []string{provider.RoundingFeature})

	c.Assert(provider.ValidateDescription(listed, nil), qt.IsNil)
	c.Assert(listed.GetEngines()[0].GetFeatures(), qt.Contains, provider.RoundingFeature)
	c.Assert(listed.GetEngines()[0].GetFeatures(), qt.Not(qt.Contains), provider.RoundingReadingsFeature)
	c.Assert(listed.GetEngines()[0].GetRounding().GetRoundTrip(), qt.Equals, roundTrip)
	c.Assert(listed.GetEngines()[0].GetRounding().GetReadings(), qt.HasLen, 0)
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
	c.Assert(unlisted.GetEngines()[0].GetFeatures(), qt.Not(qt.Contains), provider.RoundingReadingsFeature)
}
