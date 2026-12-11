//go:build integration

package integration_test

import (
	"os"
	"testing"

	qt "github.com/frankban/quicktest"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-ydb-plugin/internal/testcheck"
)

// A host that lists engine.rounding-readings reads a YDB type through the
// host type its reading names, and refuses a type change it cannot read.
// Without a reading the host reads a YDB name as it is spelled: Utf8 and the
// 64-bit Timestamp64 and Interval64 as names it reads no values of, a bare
// Interval and Datetime64 with digits after the point they do not keep. These
// tests skip on a host that does not negotiate the feature, as a released
// host that predates it does not.

// The reading shows that the change keeps every value, so `migrations
// generate` writes the rebuild without a check in the up file, and
// `migrations up` changes the type and keeps the row. Int32 under Utf8 is text
// of the number; Interval64 keeps the microseconds of an Interval and nine
// digits of days where Interval keeps five; Datetime64 keeps the whole seconds
// of a Datetime over a wider range. The down file of a wide type takes the
// column back to the narrower one, which holds fewer values, so it carries a
// check that each value survives the narrower type. The down file of Int32
// under Utf8 casts the text back to Int32; the check that direction lacks is
// stokaro/ptah#7416, so the row asserts the cast and nothing about a check.
// Without its reading Utf8 or Interval64 is a name the host reads
// no values of, and the generation is refused; a bare Interval or Datetime64
// is read with fewer or more digits than it keeps, and the up file carries a
// check that cannot fail.
func TestHostReadsAChangeAReadingKeeps_HappyPath(t *testing.T) {
	tests := []struct {
		name, from, to, value, needs, want, down string
	}{
		{name: "an integer under text", from: "Int32", to: "Utf8", value: "7", want: "Optional<Utf8>",
			down: "CAST(`n` AS Int32)"},
		{name: "an interval under a wide interval", from: "Interval", to: "Interval64", value: "Interval('PT1.123456S')",
			needs: "wide_date_time_types", want: "Optional<Interval64>",
			down: "`n` IS DISTINCT FROM CAST(CAST(`n` AS Interval) AS Interval64)"},
		{name: "a datetime under a wide datetime", from: "Datetime", to: "Datetime64", value: "Datetime('2024-01-01T10:00:00Z')",
			needs: "wide_date_time_types", want: "Optional<Datetime64>",
			down: "`n` IS DISTINCT FROM CAST(CAST(`n` AS Datetime) AS Datetime64)"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			requireHostNegotiates(c, provider.RoundingReadingsFeature)
			requireCapability(c, targetCapabilities(c), test.needs)
			directory, absolute, after, f := hostRebuildFixtureOf(c, test.from, test.to, "(1l, "+test.value+")")

			migrations, up, down := hostRebuildMigration(c, directory, after, f)
			applied, err := hostMigrate(c, directory, migrations, "migrations", "up")

			c.Assert(up, qt.Contains, "CAST(`n` AS "+test.to+")")
			c.Assert(up, qt.Not(qt.Contains), "+ptah check")
			c.Assert(down, qt.Contains, test.down)
			c.Assert(err, qt.IsNil, qt.Commentf("up:\n%s", applied))
			c.Assert(heldColumnTypes(c, f.opened, absolute)["n"], qt.Equals, test.want)
			c.Assert(f.count(c, "SELECT COUNT(*) FROM `"+absolute+"` WHERE `n` IS NOT NULL"), qt.Equals, int64(1))
		})
	}
}

// The reading shows that the change rounds or cuts a value: Float keeps 24
// bits of a Double's 53, and Datetime and Datetime64 keep none of the six
// digits after the point that Timestamp and Timestamp64 keep. So `migrations
// generate` reads the rows first, and writes into the up file the note that
// says what the change takes and the check that reads the rows again before
// the rebuild. The row keeps its value under the new type, so the check
// passes and `migrations up` changes the type. Without the reading of Float
// or Timestamp64 the host reads no values of the type and refuses the
// generation; without the reading of Timestamp it reads a bare Timestamp with
// as few digits as Datetime and writes no check.
func TestHostChecksAChangeAReadingRounds_HappyPath(t *testing.T) {
	tests := []struct {
		name, from, to, value, needs, note, check, want string
	}{
		{name: "a double under a float", from: "Double", to: "Float", value: "1.5",
			note:  "goes from Double to Float, which keeps fewer significant digits",
			check: "`n` IS DISTINCT FROM CAST(CAST(`n` AS Float) AS Double)", want: "Optional<Float>"},
		{name: "a timestamp under a datetime", from: "Timestamp", to: "Datetime", value: "Timestamp('2024-01-01T10:00:00Z')",
			note:  "goes from Timestamp to Datetime, which keeps fewer digits after the point",
			check: "`n` IS DISTINCT FROM CAST(CAST(`n` AS Datetime) AS Timestamp)", want: "Optional<Datetime>"},
		{name: "a wide timestamp under a wide datetime", from: "Timestamp64", to: "Datetime64", value: "Timestamp64('2024-01-01T10:00:00Z')",
			needs: "wide_date_time_types", note: "goes from Timestamp64 to Datetime64, which keeps fewer digits after the point",
			check: "`n` IS DISTINCT FROM CAST(CAST(`n` AS Datetime64) AS Timestamp64)", want: "Optional<Datetime64>"},
		{name: "a datetime under an integer", from: "Datetime", to: "Int64", value: "Datetime('2024-01-01T10:00:01Z')",
			note:  "goes from Datetime to Int64, which converts a time to a number",
			check: "`n` IS DISTINCT FROM CAST(CAST(`n` AS Int64) AS Datetime)", want: "Optional<Int64>"},
		{name: "a wide datetime under a datetime it fits", from: "Datetime64", to: "Datetime", value: "Datetime64('2024-01-01T10:00:01Z')",
			needs: "wide_date_time_types", note: "goes from Datetime64 to Datetime, which holds fewer values than the type the column holds",
			check: "`n` IS DISTINCT FROM CAST(CAST(`n` AS Datetime) AS Datetime64)", want: "Optional<Datetime>"},
		{name: "a wide interval under an interval it fits", from: "Interval64", to: "Interval", value: "Interval64('P2D')",
			needs: "wide_date_time_types", note: "goes from Interval64 to Interval, which holds fewer values than the type the column holds",
			check: "`n` IS DISTINCT FROM CAST(CAST(`n` AS Interval) AS Interval64)", want: "Optional<Interval>"},
		{name: "an integer under a datetime", from: "Int64", to: "Datetime", value: "1704103201l",
			note:  "goes from Int64 to Datetime, which converts a number to a time",
			check: "`n` IS DISTINCT FROM CAST(CAST(`n` AS Datetime) AS Int64)", want: "Optional<Datetime>"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			requireHostNegotiates(c, provider.RoundingReadingsFeature)
			requireCapability(c, targetCapabilities(c), test.needs)
			directory, absolute, after, f := hostRebuildFixtureOf(c, test.from, test.to, "(1l, "+test.value+")")

			migrations, up, _ := hostRebuildMigration(c, directory, after, f)
			applied, err := hostMigrate(c, directory, migrations, "migrations", "up")

			c.Assert(up, qt.Contains, `-- column "n" of table "`+directory+`.items" `+test.note)
			c.Assert(up, qt.Contains, `-- +ptah check kind=rounded-values name="`+directory+`.items.n"`)
			c.Assert(up, qt.Contains, test.check)
			c.Assert(err, qt.IsNil, qt.Commentf("up:\n%s", applied))
			c.Assert(heldColumnTypes(c, f.opened, absolute)["n"], qt.Equals, test.want)
			c.Assert(f.count(c, "SELECT COUNT(*) FROM `"+absolute+"` WHERE `n` IS NOT NULL"), qt.Equals, int64(1))
		})
	}
}

// The same changes, while the table holds a value the new type would round:
// 0.1 of a Double reads 0.10000000149011612 back from a Float, and
// 10:00:00.123456 reads 10:00:00 as a Datetime. `schema apply` reads the rows
// before it changes anything, names what the change takes and the flag that
// asks for it, and the table keeps its type and its value.
func TestHostRefusesAChangeAReadingRounds_FailurePath(t *testing.T) {
	tests := []struct {
		name, from, to, value, needs, want, held string
	}{
		{name: "a double under a float", from: "Double", to: "Float", value: "0.1",
			want: "refusing a type change that keeps fewer significant digits while the table holds values it would change", held: "Optional<Double>"},
		{name: "a timestamp under a datetime", from: "Timestamp", to: "Datetime", value: "Timestamp('2024-01-01T10:00:00.123456Z')",
			want: "refusing a type change that keeps fewer digits after the point while the table holds values it would change", held: "Optional<Timestamp>"},
		{name: "a wide timestamp under a wide datetime", from: "Timestamp64", to: "Datetime64", value: "Timestamp64('2024-01-01T10:00:00.123456Z')",
			needs: "wide_date_time_types",
			want:  "refusing a type change that keeps fewer digits after the point while the table holds values it would change", held: "Optional<Timestamp64>"},
		{name: "a wide datetime under a datetime", from: "Datetime64", to: "Datetime", value: "Datetime64('1950-01-01T10:00:00Z')",
			needs: "wide_date_time_types",
			want:  "refusing a type change that holds fewer values than the type the column holds while the table holds values it would change", held: "Optional<Datetime64>"},
		{name: "a wide date under a date", from: "Date32", to: "Date", value: "Date32('1950-01-01')",
			needs: "wide_date_time_types",
			want:  "refusing a type change that holds fewer values than the type the column holds while the table holds values it would change", held: "Optional<Date32>"},
		{name: "a wide interval under an interval", from: "Interval64", to: "Interval", value: "Interval64('P50000D')",
			needs: "wide_date_time_types",
			want:  "refusing a type change that holds fewer values than the type the column holds while the table holds values it would change", held: "Optional<Interval64>"},
		{name: "an integer under a datetime", from: "Int64", to: "Datetime", value: "-5l",
			want: "refusing a type change that converts a number to a time while the table holds values it would change", held: "Optional<Int64>"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			requireHostNegotiates(c, provider.RoundingReadingsFeature)
			requireCapability(c, targetCapabilities(c), test.needs)
			directory, absolute, after, f := hostRebuildFixtureOf(c, test.from, test.to, "(1l, "+test.value+")")

			refused, err := hostCommand(c, "schema", "apply", "--db-url", os.Getenv("PTAH_YDB_TEST_URL"), "--root-dir", after, "--schemas", directory,
				"--auto-approve", "--tx-mode", "none", "--allow-table-rebuild")

			c.Assert(err, qt.IsNotNil, qt.Commentf("schema apply:\n%s", refused))
			c.Assert(refused, qt.Contains, test.want+`: column "n" of table "`+directory+`.items" from `+test.from+" to "+test.to+", where 1 row holds a value")
			c.Assert(refused, qt.Contains, "Nothing was changed; store values the new type keeps, or ask for the change with --allow-value-rounding")
			c.Assert(heldColumnTypes(c, f.opened, absolute)["n"], qt.Equals, test.held)
			c.Assert(f.count(c, "SELECT COUNT(*) FROM `"+absolute+"` WHERE `n` = "+test.value), qt.Equals, int64(1))
		})
	}
}

// Json has no reading: it holds no number, and the host reads no values of
// it. With readings stated, the host refuses a change between a type that
// holds numbers and such a type while the table holds a value, unless asked
// to round, where without readings it plans what the provider answers. The
// fixture's one row is what makes `migrations generate` refuse and write
// nothing.
func TestHostRefusesAChangeToATypeWithoutAReading_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	requireHostNegotiates(c, provider.RoundingReadingsFeature)
	directory, absolute, after, f := hostRebuildFixtureOf(c, "Int32", "Json", "(1l, 7)")
	migrations := c.TempDir()

	refused, err := hostCommand(c, "migrations", "generate", "--db-url", os.Getenv("PTAH_YDB_TEST_URL"), "--root-dir", after, "--schemas", directory,
		"--migrations-dir", migrations, "--name", "rebuild", "--allow-table-rebuild")
	up, down := generatedPair(c, migrations)

	c.Assert(err, qt.IsNotNil, qt.Commentf("migrations generate:\n%s", refused))
	c.Assert(refused, qt.Contains, `refusing a type change that converts from or to a type Ptah reads no values of while the table holds values it would change: column "n" of table "`+directory+`.items" from Int32 to Json, where 1 row holds a value that Ptah cannot tell the new type keeps.`)
	c.Assert(up+down, qt.Equals, "")
	c.Assert(heldColumnTypes(c, f.opened, absolute)["n"], qt.Equals, "Optional<Int32>")
}

// Utf8 reads as text, and YQL's CAST parses text into a number: '0.1234567891'
// reads 0.12345679 under Float, and 'x' reads NULL under Int64. The types do
// not tell which text the number keeps, so with readings stated the host
// reads no values of the change and, while a row holds text, refuses it unless
// asked to round, even where the text converts exactly. `schema apply` names
// the column and the flag, and the table keeps its type and its row.
func TestHostRefusesTextUnderANumber_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	requireHostNegotiates(c, provider.RoundingReadingsFeature)
	directory, absolute, after, f := hostRebuildFixtureOf(c, "Utf8", "Int64", "(1l, '5'u)")

	refused, err := hostCommand(c, "schema", "apply", "--db-url", os.Getenv("PTAH_YDB_TEST_URL"), "--root-dir", after, "--schemas", directory,
		"--auto-approve", "--tx-mode", "none", "--allow-table-rebuild")

	c.Assert(err, qt.IsNotNil, qt.Commentf("schema apply:\n%s", refused))
	c.Assert(refused, qt.Contains, "refusing a type change that converts from or to a type Ptah reads no values of while the table holds values it would change")
	c.Assert(refused, qt.Contains, `column "n" of table "`+directory+`.items" from Utf8 to Int64 (the server parses text into a number or a time`)
	c.Assert(refused, qt.Contains, "where 1 row holds a value that Ptah cannot tell the new type keeps")
	c.Assert(refused, qt.Contains, "or ask for the change with --allow-value-rounding")
	c.Assert(heldColumnTypes(c, f.opened, absolute)["n"], qt.Equals, "Optional<Utf8>")
	c.Assert(f.count(c, "SELECT COUNT(*) FROM `"+absolute+"` WHERE `n` = '5'u"), qt.Equals, int64(1))
}

// YDB's CAST takes no Float back to a Datetime, so the host reads no values of
// the change and counts every value that is not NULL. Over a value `schema
// apply` refuses and the column keeps its type.
func TestHostCountsATimeUnderAFloat_FailurePath(t *testing.T) {
	c := testcheck.New(t)
	requireHostNegotiates(c, provider.RoundingReadingsFeature)
	directory, absolute, after, f := hostRebuildFixtureOf(c, "Datetime", "Float", "(1l, Datetime('2024-01-01T09:59:28Z'))")

	refused, err := hostCommand(c, "schema", "apply", "--db-url", os.Getenv("PTAH_YDB_TEST_URL"), "--root-dir", after, "--schemas", directory,
		"--auto-approve", "--tx-mode", "none", "--allow-table-rebuild")

	c.Assert(err, qt.IsNotNil, qt.Commentf("schema apply:\n%s", refused))
	c.Assert(refused, qt.Contains, "refusing a type change that converts from or to a type Ptah reads no values of while the table holds values it would change")
	c.Assert(refused, qt.Contains, `column "n" of table "`+directory+`.items" from Datetime to Float (a time and a float or a decimal`)
	c.Assert(refused, qt.Contains, "where 1 row holds a value that Ptah cannot tell the new type keeps")
	c.Assert(heldColumnTypes(c, f.opened, absolute)["n"], qt.Equals, "Optional<Datetime>")
}

// Over NULL alone the generated migration carries the IS NOT NULL check, and
// `migrations up` applies it.
func TestHostCountsATimeUnderAFloat_HappyPath(t *testing.T) {
	c := testcheck.New(t)
	requireHostNegotiates(c, provider.RoundingReadingsFeature)
	directory, absolute, after, f := hostRebuildFixtureOf(c, "Datetime", "Float", "(1l, NULL)")

	migrations, up, _ := hostRebuildMigration(c, directory, after, f)
	applied, err := hostMigrate(c, directory, migrations, "migrations", "up")

	c.Assert(up, qt.Contains, "`n` IS NOT NULL")
	c.Assert(err, qt.IsNil, qt.Commentf("up:\n%s", applied))
	c.Assert(heldColumnTypes(c, f.opened, absolute)["n"], qt.Equals, "Optional<Float>")
}
