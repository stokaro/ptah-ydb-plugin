package backend

import protocol "ptah.run/provider-sdk/protocol/experimental"

// roundTrip is true for a row whose value a conversion to {type} changes: the
// converted value, read back in the type the column holds, is not the value.
//
// YQL's CAST does not fail on a value the new type cannot hold. It returns
// NULL for an integer out of range and for a decimal too large for an
// integer, and inf for a decimal too large for a smaller decimal. A table
// rebuild copies the rows with that CAST (tablecreate.CopyStatement): it
// stops at a NULL that stands for a value, but stores a rounded decimal, inf
// and the whole part of a Double as they come. IS DISTINCT FROM counts the
// NULL too, where <> would answer NULL and leave the row out, so the check
// refuses such a row before the migration runs a statement rather than in the
// middle of the rebuild. Reading the value back in the held type compares two
// values of one type, so the condition does not depend on how YQL compares a
// decimal with an integer or two decimals of different sizes. Measured on
// 26.2.1.14: 30000000000 of an Int64 reads NULL as an Int32, 1234.567 of a
// Decimal(22,9) reads 1234.6 as a Decimal(10,1) and 1235 as an Int32,
// 12345678901.5 reads inf as a Decimal(10,1), 1.5 of a Double reads 1 as an
// Int64, and 10:00:00.123456 of a Timestamp reads 10:00:00 as a Datetime and
// its date alone as a Date.
const roundTrip = "{column} IS DISTINCT FROM CAST(CAST({column} AS {type}) AS {held})"

// rounding states how the host reads a table before a column type change that
// YDB makes without an error but that rounds or cuts a value (contract 26.5,
// engine.rounding): a decimal given a lower scale or an integer type, an
// integer given a narrower type, a number given a type of fewer significant
// digits, a Double given a decimal or an integer type, and a time given a
// coarser type. YDB alters no column type in place, so each of these is a
// rebuild that copies the rows with CAST. The host decides which type change
// is one of these; every kind reads with the same round trip.
//
// A decimal compares in its own size: the host would otherwise read
// Decimal(22,9) back as Decimal, which YQL refuses without a precision and a
// scale.
func rounding() *protocol.EngineRounding {
	return &protocol.EngineRounding{
		Decimal:   roundTrip,
		Temporal:  roundTrip,
		RoundTrip: roundTrip,
		Domains:   map[string]string{"decimal": "Decimal{args}"},
	}
}
