package schemavalidation_test

import (
	"context"
	"testing"

	qt "github.com/frankban/quicktest"
	"google.golang.org/protobuf/proto"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"

	"github.com/stokaro/ptah-ydb-plugin/internal/backend"
	"github.com/stokaro/ptah-ydb-plugin/internal/schemavalidation"
	"github.com/stokaro/ptah-ydb-plugin/internal/testcheck"
	"github.com/stokaro/ptah-ydb-plugin/internal/testcomparison"
	"github.com/stokaro/ptah-ydb-plugin/schema"
)

func emptyFeatures() *protocol.CapturedFeatures {
	empty := func() *protocol.ComparisonState {
		return &protocol.ComparisonState{Representation: protocol.ValueInput_DESIRED, Coverage: &protocol.ComparisonCoverage{}}
	}
	return &protocol.CapturedFeatures{Objects: empty(), Facets: empty()}
}

func subject(schemaName, name string) *protocol.ComparisonIdentity {
	return &protocol.ComparisonIdentity{Kind: "table", Schema: testcomparison.Part(schemaName), Name: testcomparison.Part(name)}
}

func table(schemaName, name string, columns ...*protocol.DeclaredColumn) *protocol.ValidationTable {
	return &protocol.ValidationTable{Subject: subject(schemaName, name), Declaration: &protocol.DeclaredTable{
		Name: name, Schema: schemaName, PrimaryKey: []string{"id"}, Columns: columns, Features: emptyFeatures()}}
}

func column(name, kind string, primary bool) *protocol.DeclaredColumn {
	return &protocol.DeclaredColumn{Name: name, Type: kind, Primary: primary}
}

func newRequest(tables ...*protocol.ValidationTable) *protocol.ValidateSchemaRequest {
	return &protocol.ValidateSchemaRequest{Engine: "ydb", Identifiers: &protocol.ComparisonIdentifiers{Rules: proto.CloneOf(backend.Description().Engines[0].Identifiers)},
		Capabilities: map[string]bool{"transactional_ddl": false}, Tables: tables, Features: emptyFeatures()}
}

func keyed(schemaName, name string) *protocol.ValidationTable {
	return table(schemaName, name, column("id", "Uint64", true), column("body", "Utf8", false))
}

// diagnostics runs the provider service the way the runtime does and checks
// that the SDK accepts the reply.
func diagnostics(c *qt.C, request *protocol.ValidateSchemaRequest) []*protocol.SchemaDiagnostic {
	c.Helper()
	original := proto.CloneOf(request)
	result, err := backend.New().ValidateSchema(c.Context(), request)
	c.Assert(err, qt.IsNil)
	c.Assert(result.Complete, qt.IsTrue)
	c.Assert(provider.ValidateSchemaResult(backend.Description(), request, result), qt.IsNil)
	c.Assert(proto.Equal(request, original), qt.IsTrue, qt.Commentf("validation changed its request"))
	return result.Diagnostics
}

func TestValidateSchema_HappyPath(t *testing.T) {
	t.Run("an empty schema completes", func(t *testing.T) {
		c := testcheck.New(t)
		c.Assert(diagnostics(c, newRequest()), qt.HasLen, 0)
	})
	t.Run("keyed tables in nested directories", func(t *testing.T) {
		c := testcheck.New(t)
		request := newRequest(keyed("", "plain"), keyed("app/sub", "nested"), keyed("app", "sibling"))
		c.Assert(diagnostics(c, request), qt.HasLen, 0)
	})
	t.Run("a composite key", func(t *testing.T) {
		c := testcheck.New(t)
		composite := table("", "pairs", column("a", "Uint64", true), column("b", "Utf8", true))
		composite.Declaration.PrimaryKey = []string{"a", "b"}
		c.Assert(diagnostics(c, newRequest(composite)), qt.HasLen, 0)
	})
	t.Run("directory settings are accepted unless nothing may be skipped", func(t *testing.T) {
		c := testcheck.New(t)
		request := newRequest(keyed("app", "items"))
		request.Namespaces = []*protocol.DeclaredNamespace{{Subject: &protocol.ComparisonIdentity{Kind: "schema", Name: testcomparison.Part("app")}, Name: "app", Comment: "notes"}}
		c.Assert(diagnostics(c, request), qt.HasLen, 0)
	})
	// YDB holds a UNIQUE as a global unique index, which the host reads it as
	// before it plans.
	t.Run("a UNIQUE constraint and a UNIQUE column", func(t *testing.T) {
		c := testcheck.New(t)
		unique := keyed("app", "accounts")
		unique.Declaration.Columns[1].Unique = true
		unique.Declaration.Constraints = []*protocol.DeclaredConstraint{{Name: "uq_accounts_body", Type: "unique", Columns: []string{"body", "id"}}}
		c.Assert(diagnostics(c, newRequest(unique)), qt.HasLen, 0)
	})
	t.Run("standalone enums are accepted unless nothing may be skipped", func(t *testing.T) {
		c := testcheck.New(t)
		request := newRequest()
		request.Enums = []*protocol.DeclaredEnum{{Name: "mood", Values: []string{"a", "b"}}}
		c.Assert(diagnostics(c, request), qt.HasLen, 0)
	})
}

func TestValidateSchema_Diagnostics(t *testing.T) {
	for _, test := range []struct {
		name    string
		request func() *protocol.ValidateSchemaRequest
		code    protocol.SchemaDiagnostic_Code
		kind    string
		object  string
		message string
	}{
		{"no primary key", func() *protocol.ValidateSchemaRequest {
			bare := table("app", "bare", column("id", "Uint64", false))
			bare.Declaration.PrimaryKey = nil
			return newRequest(bare)
		}, protocol.SchemaDiagnostic_UNSUPPORTED_FEATURE, "table", "app/bare", `YDB table creation requires an ordered primary key`},
		{"no columns", func() *protocol.ValidateSchemaRequest { return newRequest(table("", "hollow")) },
			protocol.SchemaDiagnostic_UNSUPPORTED_FEATURE, "table", "hollow", `YDB table creation requires columns`},
		{"unknown type", func() *protocol.ValidateSchemaRequest {
			return newRequest(table("", "typed", column("id", "Uint64", true), column("b", "Wibble", false)))
		}, protocol.SchemaDiagnostic_UNSUPPORTED_FEATURE, "table", "typed", `column "b" of table "typed": Wibble has no YDB counterpart: YDB has no type of that name`},
		// Ported from the host's TestValidateSchema_YDB: a type YDB has no
		// counterpart for is refused with the reason.
		{"a time of day", func() *protocol.ValidateSchemaRequest {
			return newRequest(table("", "timed", column("id", "Uint64", true), column("at", "TIME", false)))
		}, protocol.SchemaDiagnostic_UNSUPPORTED_FEATURE, "table", "timed", `column "at" of table "timed": TIME has no YDB counterpart: YDB has no time-of-day type`},
		{"key names no column", func() *protocol.ValidateSchemaRequest {
			misdirected := keyed("", "misdirected")
			misdirected.Declaration.PrimaryKey = []string{"nope"}
			return newRequest(misdirected)
		}, protocol.SchemaDiagnostic_INVALID_SCHEMA, "table", "misdirected", `invalid YDB primary key column`},
		// A YDB primary key is a clause of the table and has no name, so a
		// declared name is refused in the host's words rather than dropped.
		{"a named primary key", func() *protocol.ValidateSchemaRequest {
			named := keyed("app", "items")
			named.Declaration.PrimaryKeyName = "items_pk"
			return newRequest(named)
		}, protocol.SchemaDiagnostic_UNSUPPORTED_FEATURE, "table", "app/items",
			`table "app/items" declares primary key "items_pk", and ydb keeps no name for a primary key, which is a clause of the table, so the key cannot carry the name; remove the name`},
		{"a vector index", func() *protocol.ValidateSchemaRequest {
			indexed := keyed("", "indexed")
			indexed.Declaration.Indexes = []*protocol.DeclaredIndex{{Name: "by_body", Fields: []string{"body"}, Type: "vector_kmeans_tree"}}
			return newRequest(indexed)
		}, protocol.SchemaDiagnostic_UNSUPPORTED_FEATURE, "table", "indexed",
			`index "by_body": it is a vector_kmeans_tree index, and this provider creates a table with its global indexes, synchronous or asynchronous`},
		{"a CHECK constraint", func() *protocol.ValidateSchemaRequest {
			checked := keyed("", "checked")
			checked.Declaration.Constraints = []*protocol.DeclaredConstraint{{Name: "ck_checked_body", Type: "CHECK", CheckExpression: "body <> ''"}}
			return newRequest(checked)
		}, protocol.SchemaDiagnostic_UNSUPPORTED_FEATURE, "table", "checked", `YDB table creation does not support .*DeclaredTable\.constraints`},
		{"table inside a table", func() *protocol.ValidateSchemaRequest {
			return newRequest(keyed("", "a"), keyed("a", "b"))
		}, protocol.SchemaDiagnostic_INVALID_SCHEMA, "table path", "a/b", `YDB table a/b lies inside table a; a table holds no children`},
		{"directory with dots", func() *protocol.ValidateSchemaRequest {
			request := newRequest()
			request.Namespaces = []*protocol.DeclaredNamespace{{Subject: &protocol.ComparisonIdentity{Kind: "schema", Name: testcomparison.Part("a/../b")}, Name: "a/../b"}}
			return request
		}, protocol.SchemaDiagnostic_INVALID_SCHEMA, "schema", "a/../b", `invalid YDB directory declaration`},
		{"directory comment cannot be skipped", func() *protocol.ValidateSchemaRequest {
			request := newRequest()
			request.NoSkipped = true
			request.Namespaces = []*protocol.DeclaredNamespace{{Subject: &protocol.ComparisonIdentity{Kind: "schema", Name: testcomparison.Part("app")}, Name: "app", Comment: "notes"}}
			return request
		}, protocol.SchemaDiagnostic_OMITTED_DECLARATION, "schema", "app", `comment=notes would be skipped`},
		{"enum cannot be skipped", func() *protocol.ValidateSchemaRequest {
			request := newRequest()
			request.NoSkipped = true
			request.Enums = []*protocol.DeclaredEnum{{Name: "mood", Values: []string{"a"}}}
			return request
		}, protocol.SchemaDiagnostic_UNSUPPORTED_FEATURE, "enum", "mood", `enum mood, which requires .*`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			got := diagnostics(c, test.request())
			c.Assert(got, qt.HasLen, 1)
			c.Assert(got[0].Code, qt.Equals, test.code)
			c.Assert(got[0].Kind, qt.Equals, test.kind)
			c.Assert(got[0].Object, qt.Equals, test.object)
			c.Assert(got[0].Message, qt.Matches, test.message)
		})
	}
}

func TestValidateSchema_ReportsEveryRefusalInADeterministicOrder(t *testing.T) {
	c := testcheck.New(t)
	request := newRequest(
		table("", "zeta", column("id", "Uint64", true), column("b", "Wibble", false)),
		table("", "alpha", column("id", "Uint64", true), column("b", "Wibble", false)),
	)
	reversed := proto.CloneOf(request)
	reversed.Tables[0], reversed.Tables[1] = reversed.Tables[1], reversed.Tables[0]
	first, second := diagnostics(c, request), diagnostics(c, reversed)
	c.Assert(first, qt.HasLen, 2)
	c.Assert(first[0].Object, qt.Equals, "alpha")
	c.Assert(first[1].Object, qt.Equals, "zeta")
	c.Assert(first, qt.HasLen, len(second))
	for i := range first {
		c.Assert(proto.Equal(first[i], second[i]), qt.IsTrue)
	}
}

func TestValidateSchema_AccessRequirementsAndTemporaryTablesAreValidDeclarations(t *testing.T) {
	for _, payload := range []string{`{"temporary":true}`, `{"access":{}}`} {
		t.Run(payload, func(t *testing.T) {
			c := testcheck.New(t)
			declared := keyed("", "settings")
			declared.Declaration.Features = tableFacet(c, "settings", payload)
			c.Assert(diagnostics(c, newRequest(declared)), qt.HasLen, 0)
		})
	}
}

func tableFacet(c *qt.C, name, payload string) *protocol.CapturedFeatures {
	c.Helper()
	reference := &protocol.Reference{Engine: "ydb", Kind: "table", Name: name}
	model := schema.TableDesiredModel()
	values, err := backend.New().NormalizeValues(c.Context(), &protocol.NormalizeValuesRequest{Engine: "ydb", Values: []*protocol.ValueInput{
		{Id: "table", Representation: protocol.ValueInput_DESIRED, Value: &protocol.Envelope{ProviderId: schema.ProviderID, Kind: schema.TableProperties,
			SchemaVersion: 1, Encoding: model.Encoding, DefinitionSha256: model.DefinitionSha256, Owner: reference, Payload: []byte(payload)}}}})
	c.Assert(err, qt.IsNil)
	features := emptyFeatures()
	features.Facets.Records = []*protocol.ComparisonRecord{{Kind: schema.TableProperties, Subject: subject("", name), Value: values.Values[0]}}
	return features
}

func TestValidateSchema_FailurePath(t *testing.T) {
	t.Run("a canceled context returns no diagnostics", func(t *testing.T) {
		c := testcheck.New(t)
		ctx, cancel := context.WithCancel(c.Context())
		cancel()
		result, err := backend.New().ValidateSchema(ctx, newRequest(keyed("", "items")))
		c.Assert(err, qt.ErrorMatches, `.*context canceled.*`)
		c.Assert(result, qt.IsNil)
		direct, err := schemavalidation.Validate(ctx, newRequest())
		c.Assert(err, qt.ErrorIs, context.Canceled)
		c.Assert(direct, qt.IsNil)
	})
	t.Run("an identifier context the provider cannot interpret", func(t *testing.T) {
		c := testcheck.New(t)
		request := newRequest(keyed("", "items"))
		request.Identifiers.DefaultSchema = "public"
		result, err := backend.New().ValidateSchema(c.Context(), request)
		c.Assert(err, qt.ErrorMatches, `.*`)
		c.Assert(result, qt.IsNil)
	})
	t.Run("a request without the service negotiated", func(t *testing.T) {
		c := testcheck.New(t)
		result, err := backend.New().ValidateSchema(c.Context(), nil)
		c.Assert(err, qt.ErrorMatches, `.*schema validation is unavailable.*`)
		c.Assert(result, qt.IsNil)
	})
}

// A schema that declares resource pools and classifiers validates: both are
// models the provider implements, read by their own normalization.
func TestValidateSchema_WorkloadObjects(t *testing.T) {
	c := testcheck.New(t)
	request := newRequest(keyed("", "items"))
	for _, object := range []struct {
		kind, name string
		payload    string
	}{
		{schema.ResourcePoolProperties, "reporting", `{"concurrentQueryLimit":10}`},
		{schema.ResourcePoolClassifierProperties, "reporters", `{"resourcePool":"reporting","rank":"100"}`},
	} {
		model := schema.NativeDesiredModel(object.kind)
		values, err := backend.New().NormalizeValues(c.Context(), &protocol.NormalizeValuesRequest{Engine: "ydb", Values: []*protocol.ValueInput{
			{Id: object.name, Representation: protocol.ValueInput_DESIRED, Value: &protocol.Envelope{ProviderId: schema.ProviderID, Kind: object.kind, SchemaVersion: 1,
				Encoding: model.Encoding, DefinitionSha256: model.DefinitionSha256, Owner: &protocol.Reference{Engine: "ydb", Kind: object.kind, Name: object.name}, Payload: []byte(object.payload)}}}})
		c.Assert(err, qt.IsNil)
		request.Features.Objects.Records = append(request.Features.Objects.Records, &protocol.ComparisonRecord{Kind: object.kind,
			Subject: &protocol.ComparisonIdentity{Kind: object.kind, Schema: testcomparison.Part(""), Name: testcomparison.Part(object.name)}, Value: values.Values[0]})
	}
	c.Assert(diagnostics(c, request), qt.HasLen, 0)
}

func TestValidateSchema_SecretCapability(t *testing.T) {
	for _, test := range []struct {
		name      string
		supported bool
		findings  int
	}{
		{name: "supported", supported: true},
		{name: "unavailable", findings: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			request := newRequest()
			request.Capabilities["secrets"] = test.supported
			model := schema.NativeDesiredModel(schema.SecretProperties)
			values, err := backend.New().NormalizeValues(c.Context(), &protocol.NormalizeValuesRequest{Engine: "ydb", Values: []*protocol.ValueInput{{Id: "secret", Representation: protocol.ValueInput_DESIRED,
				Value: &protocol.Envelope{ProviderId: schema.ProviderID, Kind: schema.SecretProperties, SchemaVersion: 1, Encoding: model.Encoding, DefinitionSha256: model.DefinitionSha256,
					Owner: &protocol.Reference{Engine: "ydb", Kind: schema.SecretProperties, Name: "pw"}, Payload: []byte(`{"valueEnv":"PTAH_SECRET_PW"}`)}}}})
			c.Assert(err, qt.IsNil)
			request.Features.Objects.Records = []*protocol.ComparisonRecord{{Kind: schema.SecretProperties, Subject: &protocol.ComparisonIdentity{Kind: schema.SecretProperties, Name: testcomparison.Part("pw")}, Value: values.Values[0]}}
			got := diagnostics(c, request)
			c.Assert(got, qt.HasLen, test.findings)
			for _, diagnostic := range got {
				c.Assert(diagnostic.Code, qt.Equals, protocol.SchemaDiagnostic_UNSUPPORTED_FEATURE)
				c.Assert(diagnostic.Feature, qt.Equals, "secrets")
			}
		})
	}
}

// A secret refused on a target without secrets is named by its path, as its
// other refusals name it, so two directories' secrets of one name stay apart.
func TestValidateSchema_SecretCapabilityNamesThePath(t *testing.T) {
	c := testcheck.New(t)
	request := newRequest()
	request.Capabilities["secrets"] = false
	model := schema.NativeDesiredModel(schema.SecretProperties)
	values, err := backend.New().NormalizeValues(c.Context(), &protocol.NormalizeValuesRequest{Engine: "ydb", Values: []*protocol.ValueInput{{Id: "secret", Representation: protocol.ValueInput_DESIRED,
		Value: &protocol.Envelope{ProviderId: schema.ProviderID, Kind: schema.SecretProperties, SchemaVersion: 1, Encoding: model.Encoding, DefinitionSha256: model.DefinitionSha256,
			Owner: &protocol.Reference{Engine: "ydb", Kind: schema.SecretProperties, Schema: "app", Name: "pw"}, Payload: []byte(`{"valueEnv":"PTAH_SECRET_PW"}`)}}}})
	c.Assert(err, qt.IsNil)
	request.Features.Objects.Records = []*protocol.ComparisonRecord{{Kind: schema.SecretProperties,
		Subject: &protocol.ComparisonIdentity{Kind: schema.SecretProperties, Schema: testcomparison.Part("app"), Name: testcomparison.Part("pw")}, Value: values.Values[0]}}

	got := diagnostics(c, request)

	c.Assert(got, qt.HasLen, 1)
	c.Assert(got[0].Message, qt.Matches, `secret app/pw requires the unavailable target capability secrets.*`)
}

// A request that asks for no skipped declarations hears what an offline
// render of each table's creation goes without, in the words of the host's
// bundled validation: the part of a column's declared type YDB does not keep,
// and a Serial's start and increment, each named by the column's directory,
// table and name. Measured with built-in 74de0b65b, `schema validate
// --no-skipped` (G219, G220); the corpus row type-modifiers holds the host's
// answer for the first. A request that does not ask hears none of it.
func TestValidateSchema_ReportsOmissions_HappyPath(t *testing.T) {
	declared := func() []*protocol.ValidationTable {
		return []*protocol.ValidationTable{
			table("app/sub", "accounts", column("id", "BIGINT", true), &protocol.DeclaredColumn{Name: "email", Type: "VARCHAR(255)", Nullable: true},
				&protocol.DeclaredColumn{Name: "seen", Type: "TIMESTAMP(3)", Nullable: true}, &protocol.DeclaredColumn{Name: "note", Type: "TEXT", Nullable: true}),
			table("app", "orders", &protocol.DeclaredColumn{Name: "id", Type: "BIGSERIAL", Primary: true, IdentityStart: "100", IdentityIncrement: "5"}),
		}
	}
	for _, test := range []struct {
		name      string
		noSkipped bool
		want      []string
	}{
		{name: "asked", noSkipped: true, want: []string{
			`column app.orders.id: identity increment=5 would be skipped`,
			`column app.orders.id: identity start=100 would be skipped`,
			`column app/sub.accounts.email: type modifier=VARCHAR(255): length 255 would be skipped`,
			`column app/sub.accounts.seen: type modifier=TIMESTAMP(3): precision 3 (YDB keeps microseconds) would be skipped`,
		}},
		{name: "not asked", want: make([]string, 0)},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := testcheck.New(t)
			request := newRequest(declared()...)
			request.NoSkipped = test.noSkipped
			request.Capabilities = map[string]bool{"transactional_ddl": false, "serial_columns": true, "serial_sequence_options": true, "wide_date_time_types": true}

			got := diagnostics(c, request)

			texts := make([]string, 0, len(got))
			for _, diagnostic := range got {
				c.Assert(diagnostic.Code, qt.Equals, protocol.SchemaDiagnostic_OMITTED_DECLARATION)
				texts = append(texts, diagnostic.Kind+" "+diagnostic.Object+": "+diagnostic.Message)
			}
			c.Assert(texts, qt.DeepEquals, test.want)
		})
	}
}
