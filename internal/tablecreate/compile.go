// Package tablecreate compiles captured declarations into native row-table requests.
package tablecreate

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ydb-platform/ydb-go-genproto/protos/Ydb_Table"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	protocol "ptah.run/provider-sdk/protocol/experimental"

	"github.com/stokaro/ptah-ydb-plugin/internal/columnsemantics"
	native "github.com/stokaro/ptah-ydb-plugin/internal/nativeprotocol"
	"github.com/stokaro/ptah-ydb-plugin/internal/ydbcomment"
	"github.com/stokaro/ptah-ydb-plugin/internal/ydbtype"
	"github.com/stokaro/ptah-ydb-plugin/schema"
)

// Compile preserves explicit key order and native settings. The result has no
// session or path: execution must bind both after checking the captured owner.
// Unknown or unimplemented populated fields refuse the complete declaration.
func Compile(owner *protocol.Reference, table *protocol.DeclaredTable, caps map[string]bool) (*Ydb_Table.CreateTableRequest, error) {
	result, err := predictedCreation(owner, table, caps)
	if err != nil {
		return nil, err
	}
	if err := targetRefusal(owner, result, caps); err != nil {
		return nil, err
	}
	return result, nil
}

// targetRefusal refuses a creation the target cannot make as compiled: the
// settings of a Serial's sequence, and a family's cache mode, each of which
// the target takes only with a capability.
func targetRefusal(owner *protocol.Reference, request *Ydb_Table.CreateTableRequest, caps map[string]bool) error {
	if err := serialSettingsRefusal(request, tableLabel(owner), caps); err != nil {
		return err
	}
	return creationCacheModeError(owner, request, caps)
}

// creationCacheModeError refuses a family's cache mode on a target that does not
// take one. Unlike the settings of a Serial's sequence, a declaration can be
// checked for it alone: a target without the capability holds no cache mode.
func creationCacheModeError(owner *protocol.Reference, request *Ydb_Table.CreateTableRequest, caps map[string]bool) error {
	if reason := creationCacheModeRefusal(fmt.Sprintf("table %q declares column family cache mode", tableLabel(owner)), request, caps); reason != "" {
		return unsupported("%s", reason)
	}
	return nil
}

// predictedCreation is the creation Compile writes, before it asks whether
// the target takes the settings of its Serial sequences.
func predictedCreation(owner *protocol.Reference, table *protocol.DeclaredTable, caps map[string]bool) (*Ydb_Table.CreateTableRequest, error) {
	result, settings, err := compile(owner, table, caps)
	if err != nil {
		return nil, err
	}
	if err := validateCreateSettings(settings); err != nil {
		return nil, err
	}
	return result, nil
}

// compile checks the captured declaration and returns its creation operands.
// Access and session lifetime policy are checked by the creation entry point.
func compile(owner *protocol.Reference, table *protocol.DeclaredTable, caps map[string]bool) (*Ydb_Table.CreateTableRequest, *native.RowTableIntent, error) {
	if err := validateOwner(owner); err != nil {
		return nil, nil, err
	}
	key, err := declaredKey(owner, table)
	if err != nil {
		return nil, nil, err
	}
	settings, columns, err := features(owner, table.Features)
	if err != nil {
		return nil, nil, err
	}
	key = effectiveUniqueKey(table, key, settings.PrimaryKey)
	table, err = lowerUniqueness(table, key)
	if err != nil {
		return nil, nil, err
	}
	if err := only(table, "name", "schema", "primary_key", "primary_key_parts", "columns", "features", "indexes"); err != nil {
		return nil, nil, err
	}
	if table.Name != owner.Name || table.Schema != owner.Schema {
		return nil, nil, fmt.Errorf("YDB table declaration has a different identity")
	}

	if err := validateTableAttributes(settings.Attributes); err != nil {
		return nil, nil, err
	}
	result := &Ydb_Table.CreateTableRequest{
		PrimaryKey:           key,
		StoreType:            Ydb_Table.StoreType_STORE_TYPE_ROW,
		TtlSettings:          proto.CloneOf(settings.TtlSettings),
		StorageSettings:      proto.CloneOf(settings.StorageSettings),
		Attributes:           maps.Clone(settings.Attributes),
		PartitioningSettings: proto.CloneOf(settings.PartitioningSettings),
		KeyBloomFilter:       settings.KeyBloomFilter,
		ReadReplicasSettings: proto.CloneOf(settings.ReadReplicasSettings),
		Tiering:              settings.Tiering,
	}
	for _, family := range settings.ColumnFamilies {
		result.ColumnFamilies = append(result.ColumnFamilies, schema.RequestFamily(family))
	}
	if len(settings.PrimaryKey) > 0 {
		if len(result.PrimaryKey) != 0 && !slices.Equal(result.PrimaryKey, settings.PrimaryKey) {
			return nil, nil, fmt.Errorf("common and native YDB primary key orders disagree")
		}
		result.PrimaryKey = slices.Clone(settings.PrimaryKey)
	}
	names, err := compileRowColumns(result, table, columns, caps)
	if err != nil {
		return nil, nil, err
	}
	if err := validateReferences(result, names); err != nil {
		return nil, nil, err
	}
	if err := validateColumnUses(TextPath(table.Schema, table.Name), result); err != nil {
		return nil, nil, err
	}
	if result.Indexes, err = declaredIndexes(table, result.PrimaryKey, result.Columns); err != nil {
		return nil, nil, err
	}
	if wanted := layoutOf(settings); wanted.partitions() != 0 {
		types, err := keyTypes(result.PrimaryKey, result.Columns)
		if err != nil {
			return nil, nil, err
		}
		started, err := wanted.request(types)
		if err != nil {
			return nil, nil, fmt.Errorf("the starting layout: %w", err)
		}
		result.Partitions = started.Partitions
	}
	return result, settings, nil
}

func validateTableAttributes(attributes map[string]string) error {
	for key := range attributes {
		if ydbcomment.IsKey(key) {
			return unsupported("YDB table attribute %q is where Ptah keeps a comment; declare the comment instead", key)
		}
	}
	return nil
}

func validateCreateSettings(settings *native.RowTableIntent) error {
	if settings.Access != nil {
		return fmt.Errorf("YDB table creation cannot establish access requirements before creation")
	}
	if settings.Temporary {
		return fmt.Errorf("temporary YDB tables need an explicit session lifetime")
	}
	return nil
}

func compileRowColumns(result *Ydb_Table.CreateTableRequest, table *protocol.DeclaredTable, columns map[string]*native.ColumnIntent, caps map[string]bool) (map[string]bool, error) {
	names := make(map[string]bool, len(table.Columns))
	var marked []string
	for _, column := range table.Columns {
		declared := proto.CloneOf(column)
		declared.Nullable = columnsemantics.EffectiveNullable(column, column.Primary || slices.Contains(result.PrimaryKey, column.Name))
		compiled, err := compileColumn(TextPath(table.Schema, table.Name), declared, columns[column.GetName()], caps)
		if err != nil {
			return nil, err
		}
		if names[column.Name] {
			return nil, fmt.Errorf("duplicate YDB column")
		}
		names[column.Name] = true
		if column.Primary {
			marked = append(marked, column.Name)
		}
		result.Columns = append(result.Columns, compiled)
	}
	if len(result.Columns) == 0 {
		return nil, unsupported("YDB table creation requires columns")
	}
	for name := range columns {
		if !names[name] {
			return nil, fmt.Errorf("YDB column properties name no declared column")
		}
	}
	// A declaration that orders no key takes the columns it marks primary
	// in the order it declares them, as the host's embedded engine does:
	// measured with host v0.19.0, a YAML table with two such columns is
	// created with PRIMARY KEY (first, second) in declaration order.
	if len(result.PrimaryKey) == 0 {
		if len(marked) == 0 {
			return nil, unsupported("YDB table creation requires an ordered primary key")
		}
		result.PrimaryKey = slices.Clone(marked)
	}
	keys := make(map[string]bool, len(result.PrimaryKey))
	for _, key := range result.PrimaryKey {
		if !names[key] || keys[key] {
			return nil, fmt.Errorf("invalid YDB primary key column")
		}
		keys[key] = true
	}
	for _, key := range marked {
		if !keys[key] {
			return nil, fmt.Errorf("YDB column key membership disagrees with the ordered key")
		}
	}
	return names, nil
}

// declaredKey is the ordered key a declaration states: its key columns, as
// the key and as the parts a SQL schema writes it in. A YDB key part is a
// column and nothing else, so a part with a prefix or a direction is
// refused, and so are parts that name other columns than the key does.
// declaredKey returns the key columns of the table owner names. A YDB primary
// key is a clause of CREATE TABLE and has no name of its own, so a declared
// name is refused in the words the host uses for an engine whose grammar has
// no named primary key, rather than by the check of fields the provider does
// not carry, which says nothing about the cause.
func declaredKey(owner *protocol.Reference, table *protocol.DeclaredTable) ([]string, error) {
	if name := table.GetPrimaryKeyName(); name != "" {
		return nil, unsupported("table %q declares primary key %q, and ydb keeps no name for a primary key, which is a "+
			"clause of the table, so the key cannot carry the name; remove the name", tableLabel(owner), name)
	}
	key := slices.Clone(table.GetPrimaryKey())
	if len(table.GetPrimaryKeyParts()) == 0 {
		return key, nil
	}
	parts := make([]string, 0, len(table.GetPrimaryKeyParts()))
	for _, part := range table.GetPrimaryKeyParts() {
		if err := only(part, "column"); err != nil {
			return nil, err
		}
		parts = append(parts, part.GetColumn())
	}
	if len(key) != 0 && !slices.Equal(key, parts) {
		return nil, fmt.Errorf("the key parts of a YDB table declaration disagree with its key")
	}
	return parts, nil
}

// compileColumn compiles one column of the table at path table, which a
// refusal names.
func compileColumn(table string, column *protocol.DeclaredColumn, settings *native.ColumnIntent, caps map[string]bool) (*Ydb_Table.ColumnMeta, error) {
	if err := only(column, "name", "type", "type_raw_sql", "type_is_declared_text", "nullable", "primary", "default_value", "default_set", "default_expression",
		"auto_increment", "identity_generation", "identity_start", "identity_increment", "identity_options"); err != nil {
		return nil, err
	}
	if !validName(column.Name) {
		return nil, fmt.Errorf("invalid YDB column name")
	}
	// A detail YDB's type does not keep, such as the length of VARCHAR(80),
	// is left out, and the column takes the type that holds the values, as
	// the host's built-in engine creates it: YDB has no length-limited string,
	// so Utf8 is the only column a VARCHAR declaration can have.
	subject := fmt.Sprintf("column %q of table %q", column.Name, table)
	mapping, err := ydbtype.Map(column.Type, ydbtype.Capabilities(caps))
	if err != nil {
		return nil, unsupported("%s: %s", subject, err)
	}
	stored, sequence, err := serialColumn(subject, column, mapping, caps)
	if err != nil {
		return nil, err
	}
	// A Serial column is NOT NULL whatever the declaration says.
	nullable := column.Nullable && sequence == nil
	value, err := schema.StorageType(stored)
	if err != nil {
		return nil, unsupported("%s", err)
	}
	if nullable {
		value = schema.Optional(value)
	}
	result := &Ydb_Table.ColumnMeta{Name: column.Name, Type: value, NotNull: new(!nullable)}
	if sequence != nil {
		result.DefaultValue = &Ydb_Table.ColumnMeta_FromSequence{FromSequence: sequence}
	} else {
		literal, err := columnsemantics.NativeDefault(column, mapping.Type, caps)
		if err != nil {
			return nil, unsupported("%s", err)
		}
		if literal != nil {
			result.DefaultValue = &Ydb_Table.ColumnMeta_FromLiteral{FromLiteral: literal}
		}
	}
	if settings == nil {
		return result, nil
	}
	if err := applyColumnSettings(subject, column, settings, stored, sequence, result); err != nil {
		return nil, err
	}
	return result, nil
}

// applyColumnSettings gives the compiled column result the family and the
// default its native settings state. stored is the column's type and
// sequence its Serial sequence, nil for none; subject names the column.
func applyColumnSettings(subject string, column *protocol.DeclaredColumn, settings *native.ColumnIntent, stored string, sequence *Ydb_Table.SequenceDescription, result *Ydb_Table.ColumnMeta) error {
	if err := only(settings, "family", "literal", "sequence", "drop_default"); err != nil {
		return err
	}
	literal := proto.CloneOf(settings.GetLiteral())
	// DescribeTable reports a bare typed literal even when the column itself
	// is optional. Compare and write the default in the column's type, as the
	// common column's default does.
	if literal != nil && result.Type.GetOptionalType() != nil && proto.Equal(literal.Type, result.Type.GetOptionalType().GetItem()) {
		literal.Type = proto.CloneOf(result.Type)
	}
	// A declaration converted from a read states a column's default twice,
	// as the common column's default and as the native one, and the two must
	// agree. Any other declaration states a default once.
	switch {
	case settings.GetSequence() != nil:
		if err := sameSerial(subject, column.Name, stored, sequence, settings.GetSequence()); err != nil {
			return err
		}
	case literal != nil && proto.Equal(literal, result.GetFromLiteral()):
	case settings.GetDefaultValue() != nil && (column.DefaultSet || column.DefaultValue != "" || sequence != nil):
		return unsupported("a column default must have one declaration, common or native")
	}
	result.Family = settings.Family
	if literal != nil {
		// A literal is a typed native value, never SQL text. Type conversion
		// belongs to the server; require an exact type to avoid implicit casts.
		if !proto.Equal(literal.Type, result.Type) {
			return fmt.Errorf("YDB literal default type differs from the column type")
		}
		result.DefaultValue = &Ydb_Table.ColumnMeta_FromLiteral{FromLiteral: literal}
	}
	return nil
}

// validateColumnUses refuses a creation YDB would refuse only once the call
// runs, as the host's embedded engine refused it: a key over a type
// YDB cannot order, and a TTL over a column YDB reads no TTL from. table
// names the table in a refusal.
func validateColumnUses(table string, request *Ydb_Table.CreateTableRequest) error {
	types := make(map[string]string, len(request.GetColumns()))
	for _, column := range request.GetColumns() {
		if kind, _, err := schema.ColumnType(column.GetType()); err == nil {
			types[column.GetName()] = kind
		}
	}
	for _, key := range request.GetPrimaryKey() {
		if kind, found := types[key]; found && !keyComparable(kind) {
			return unsupported("the primary key of table %q: column %q is %s, which YDB refuses in a key (`wrong key type %s`)", table, key, kind, kind)
		}
	}
	if ttl := request.GetTtlSettings(); ttl != nil {
		column := ttlColumn(ttl)
		if kind, found := types[column]; found {
			if reason := TTLColumnRefusal(column, kind, ttl.GetValueSinceUnixEpoch() != nil); reason != "" {
				return unsupported("the TTL %s", reason)
			}
		}
	}
	return nil
}

func validateReferences(request *Ydb_Table.CreateTableRequest, names map[string]bool) error {
	for _, name := range request.PartitioningSettings.GetPartitionBy() {
		if !names[name] {
			return fmt.Errorf("YDB partitioning names no declared column")
		}
	}
	if ttl := request.TtlSettings; ttl != nil {
		name := ttl.GetDateTypeColumn().GetColumnName()
		if name == "" {
			name = ttl.GetValueSinceUnixEpoch().GetColumnName()
		}
		if !names[name] {
			return fmt.Errorf("YDB TTL names no declared column")
		}
	}
	families := map[string]bool{"default": true}
	for _, family := range request.ColumnFamilies {
		families[family.Name] = true
	}
	for _, column := range request.Columns {
		if column.Family != "" && !families[column.Family] {
			return fmt.Errorf("YDB column names no declared family")
		}
	}
	return nil
}

func only(value proto.Message, allowed ...string) error {
	if err := schema.Known(value); err != nil {
		return err
	}
	var result error
	value.ProtoReflect().Range(func(field protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if !slices.Contains(allowed, string(field.Name())) {
			result = unsupported("YDB table creation does not support %s", field.FullName())
		}
		return result == nil
	})
	return result
}

// realmDirectory is the directory at the root of a database that holds the dev
// realms, which internal/connection names; this package links no connection code.
const realmDirectory = "ptah_dev"

func validName(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00/\\") && value != "." && value != ".."
}

func validateOwner(owner *protocol.Reference) error {
	if err := only(owner, "engine", "kind", "database", "schema", "name"); err != nil {
		return err
	}
	if owner.Engine != "ydb" || owner.Kind != "table" || !validName(owner.Name) || (owner.Schema == "" && (owner.Name == "ptah_locks" || owner.Name == realmDirectory)) {
		return fmt.Errorf("invalid YDB table owner")
	}
	if first, _, _ := strings.Cut(owner.Schema, "/"); first == realmDirectory {
		// The directory of the dev realms belongs to other runs at the root of a database.
		return fmt.Errorf("invalid YDB table namespace")
	}
	for part := range strings.SplitSeq(owner.Schema, "/") {
		if owner.Schema != "" && !validName(part) {
			return fmt.Errorf("invalid YDB table namespace")
		}
	}
	if owner.Database != "" {
		if !strings.HasPrefix(owner.Database, "/") || owner.Database == "/" {
			return fmt.Errorf("invalid YDB database path")
		}
		for part := range strings.SplitSeq(owner.Database[1:], "/") {
			if !validName(part) {
				return fmt.Errorf("invalid YDB database path")
			}
		}
	}
	return nil
}
