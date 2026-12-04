package treasure

import (
	"bytes"
	"encoding/gob"
	"encoding/hex"
	"reflect"
	"testing"

	"github.com/hydraide/hydraide/app/core/hydra/swamp/treasure/guard"
	"github.com/stretchr/testify/require"
)

// zeroValueCase is one content type at the value gob drops from a record
// (or, for the controls, at a value it keeps).
type zeroValueCase struct {
	name     string
	set      func(tr Treasure, g guard.ID)
	wantType ContentType
	// check verifies the value read back (only for non-void types)
	check func(t *testing.T, tr Treasure)
	// droppedByGob marks the cases the pre-v3.19.12 encoder lost: they
	// loaded back as void.
	droppedByGob bool
}

func zeroValueCases() []zeroValueCase {
	return []zeroValueCase{
		{"uint8 0", func(tr Treasure, g guard.ID) { tr.SetContentUint8(g, 0) }, ContentTypeUint8, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentUint8()
			require.NoError(t, err)
			require.Equal(t, uint8(0), v)
		}, true},
		{"uint16 0", func(tr Treasure, g guard.ID) { tr.SetContentUint16(g, 0) }, ContentTypeUint16, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentUint16()
			require.NoError(t, err)
			require.Equal(t, uint16(0), v)
		}, true},
		{"uint32 0", func(tr Treasure, g guard.ID) { tr.SetContentUint32(g, 0) }, ContentTypeUint32, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentUint32()
			require.NoError(t, err)
			require.Equal(t, uint32(0), v)
		}, true},
		{"uint64 0", func(tr Treasure, g guard.ID) { tr.SetContentUint64(g, 0) }, ContentTypeUint64, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentUint64()
			require.NoError(t, err)
			require.Equal(t, uint64(0), v)
		}, true},
		{"int8 0", func(tr Treasure, g guard.ID) { tr.SetContentInt8(g, 0) }, ContentTypeInt8, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentInt8()
			require.NoError(t, err)
			require.Equal(t, int8(0), v)
		}, true},
		{"int16 0", func(tr Treasure, g guard.ID) { tr.SetContentInt16(g, 0) }, ContentTypeInt16, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentInt16()
			require.NoError(t, err)
			require.Equal(t, int16(0), v)
		}, true},
		{"int32 0", func(tr Treasure, g guard.ID) { tr.SetContentInt32(g, 0) }, ContentTypeInt32, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentInt32()
			require.NoError(t, err)
			require.Equal(t, int32(0), v)
		}, true},
		{"int64 0", func(tr Treasure, g guard.ID) { tr.SetContentInt64(g, 0) }, ContentTypeInt64, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentInt64()
			require.NoError(t, err)
			require.Equal(t, int64(0), v)
		}, true},
		{"float32 0", func(tr Treasure, g guard.ID) { tr.SetContentFloat32(g, 0) }, ContentTypeFloat32, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentFloat32()
			require.NoError(t, err)
			require.Equal(t, float32(0), v)
		}, true},
		{"float64 0", func(tr Treasure, g guard.ID) { tr.SetContentFloat64(g, 0) }, ContentTypeFloat64, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentFloat64()
			require.NoError(t, err)
			require.Equal(t, float64(0), v)
		}, true},
		{"string empty", func(tr Treasure, g guard.ID) { tr.SetContentString(g, "") }, ContentTypeString, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentString()
			require.NoError(t, err)
			require.Equal(t, "", v)
		}, true},
		{"bool false", func(tr Treasure, g guard.ID) { tr.SetContentBool(g, false) }, ContentTypeBoolean, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentBool()
			require.NoError(t, err)
			require.False(t, v)
		}, true},
		{"byte array empty", func(tr Treasure, g guard.ID) { tr.SetContentByteArray(g, []byte{}) }, ContentTypeByteArray, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentByteArray()
			require.NoError(t, err)
			require.NotNil(t, v)
			require.Empty(t, v)
		}, true},
		{"uint32 slice empty", func(tr Treasure, _ guard.ID) { _ = tr.Uint32SlicePush(nil) }, ContentTypeUint32Slice, func(t *testing.T, tr Treasure) {
			size, err := tr.Uint32SliceSize()
			require.NoError(t, err)
			require.Equal(t, 0, size)
		}, true},
		// controls: values gob always kept
		{"void", func(tr Treasure, g guard.ID) { tr.SetContentVoid(g) }, ContentTypeVoid, nil, false},
		{"int64 -7", func(tr Treasure, g guard.ID) { tr.SetContentInt64(g, -7) }, ContentTypeInt64, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentInt64()
			require.NoError(t, err)
			require.Equal(t, int64(-7), v)
		}, false},
		{"string hello", func(tr Treasure, g guard.ID) { tr.SetContentString(g, "hello") }, ContentTypeString, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentString()
			require.NoError(t, err)
			require.Equal(t, "hello", v)
		}, false},
		{"bool true", func(tr Treasure, g guard.ID) { tr.SetContentBool(g, true) }, ContentTypeBoolean, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentBool()
			require.NoError(t, err)
			require.True(t, v)
		}, false},
		{"byte array 0x00", func(tr Treasure, g guard.ID) { tr.SetContentByteArray(g, []byte{0}) }, ContentTypeByteArray, func(t *testing.T, tr Treasure) {
			v, err := tr.GetContentByteArray()
			require.NoError(t, err)
			require.Equal(t, []byte{0}, v)
		}, false},
		{"uint32 slice [0 5]", func(tr Treasure, _ guard.ID) { _ = tr.Uint32SlicePush([]uint32{0, 5}) }, ContentTypeUint32Slice, func(t *testing.T, tr Treasure) {
			v, err := tr.Uint32SliceGetAll()
			require.NoError(t, err)
			require.Equal(t, []uint32{0, 5}, v)
		}, false},
	}
}

// newZeroValueTreasure builds a treasure with the case's content and zero
// metadata apart from the key (CreatedAt etc. at 0 must stay 0).
func newZeroValueTreasure(tc zeroValueCase) Treasure {
	tr := New(MySaveMethod)
	g := tr.StartTreasureGuard(true)
	tr.BodySetKey(g, "k")
	tc.set(tr, g)
	tr.ReleaseTreasureGuard(g)
	return tr
}

func encodeTreasure(t *testing.T, tr Treasure) []byte {
	t.Helper()
	g := tr.StartTreasureGuard(true)
	defer tr.ReleaseTreasureGuard(g)
	b, err := tr.ConvertToByte(g)
	require.NoError(t, err)
	return b
}

func decodeTreasure(t *testing.T, b []byte) Treasure {
	t.Helper()
	tr := New(MySaveMethod)
	g := tr.StartTreasureGuard(true)
	defer tr.ReleaseTreasureGuard(g)
	require.NoError(t, tr.LoadFromByte(g, b, "file"))
	return tr
}

// legacyEncode is the encoder of servers before v3.19.12: the Model itself,
// gob-encoded.
func legacyEncode(t *testing.T, m Model) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, gob.NewEncoder(&buf).Encode(m))
	return buf.Bytes()
}

// legacyDecode is the decoder of servers before v3.19.12 (and what a
// downgraded server does with a new record): gob into a fresh Model.
func legacyDecode(t *testing.T, b []byte) Model {
	t.Helper()
	var m Model
	require.NoError(t, gob.NewDecoder(bytes.NewReader(b)).Decode(&m))
	return m
}

func modelOf(tr Treasure) Model {
	in := tr.(*treasure)
	in.mu.RLock()
	defer in.mu.RUnlock()
	m := in.treasure
	m.FileName = nil
	return m
}

// TestTreasure_ZeroValueKeepsItsTypeOnRoundTrip encodes and decodes every
// content type at its zero value. gob omits zero values, so before the fix
// every numeric 0, false, "" and empty slice came back as a void treasure.
func TestTreasure_ZeroValueKeepsItsTypeOnRoundTrip(t *testing.T) {
	for _, tc := range zeroValueCases() {
		t.Run(tc.name, func(t *testing.T) {
			src := newZeroValueTreasure(tc)
			require.Equal(t, tc.wantType, src.GetContentType(), "precondition: type before encoding")

			got := decodeTreasure(t, encodeTreasure(t, src))
			require.Equal(t, tc.wantType, got.GetContentType(), "content type after a round trip")
			if tc.check != nil {
				tc.check(t, got)
			}
			require.Equal(t, "k", got.GetKey())
			require.Zero(t, got.GetCreatedAt())
			require.Zero(t, got.GetModifiedAt())
			require.Zero(t, got.GetExpirationTime())
			require.Empty(t, got.GetCreatedBy())
		})
	}
}

// TestTreasure_LegacyRecordsDecodeAsBefore feeds records written by the old
// encoder to the new decoder: they must load exactly as the old decoder
// loaded them (a dropped zero stays void, the record carries no type).
func TestTreasure_LegacyRecordsDecodeAsBefore(t *testing.T) {
	for _, tc := range zeroValueCases() {
		t.Run(tc.name, func(t *testing.T) {
			src := newZeroValueTreasure(tc)
			old := legacyEncode(t, modelOf(src))

			want := legacyDecode(t, old)
			got := decodeTreasure(t, old)
			require.Equal(t, want, modelOf(got), "the new decoder must load an old record exactly as the old one did")
			if tc.droppedByGob {
				require.Equal(t, ContentTypeVoid, got.GetContentType(), "an old record lost the zero: it stays void, no type is guessed")
			} else {
				require.Equal(t, tc.wantType, got.GetContentType())
			}
		})
	}
}

// Records written by the pre-v3.19.12 ConvertToByte (key "k", CreatedAt
// 1700000000000000000), captured from that code before the fix. Every record
// starts with the gob type definitions of Model and Content; the value part
// follows. The int64 0, the empty string and the false bool were written as
// the same bytes: the value was gone from the record.
const (
	legacyRecordTypes = "ffb27f030101054d6f64656c01ff8000010b01034b6579010c000107436f6e74656e7401ff8200010943726561746564" +
		"41740104000109437265617465644279010c0001104372656174656442794368616e676564010200010944656c657465" +
		"644174010400010944656c657465644279010c00010a4d6f6469666965644174010400010a4d6f646966696564427901" +
		"0c00010e45787069726174696f6e54696d65010400010846696c654e616d65010c000000ffbdff8103010107436f6e74" +
		"656e7401ff8200010f0104566f6964010200010555696e7438010600010655696e743136010600010655696e74333201" +
		"0600010655696e7436340106000104496e74380104000105496e7431360104000105496e7433320104000105496e7436" +
		"340104000107466c6f617433320108000107466c6f617436340108000106537472696e67010c000107426f6f6c65616e" +
		"0102000109427974654172726179010a00010b55696e743332536c696365010a000000"
	legacyRecordZeroLost   = legacyRecordTypes + "12ff8001016b010001f82f2f39fc6c54000000"
	legacyRecordInt64Seven = legacyRecordTypes + "14ff8001016b01090e0001f82f2f39fc6c54000000"
	legacyRecordStringHi   = legacyRecordTypes + "19ff8001016b010c0568656c6c6f0001f82f2f39fc6c54000000"
	legacyRecordVoid       = legacyRecordTypes + "14ff8001016b0101010001f82f2f39fc6c54000000"
)

// TestTreasure_LegacyGoldenRecords decodes bytes the old server wrote.
func TestTreasure_LegacyGoldenRecords(t *testing.T) {
	load := func(h string) Treasure {
		b, err := hex.DecodeString(h)
		require.NoError(t, err)
		tr := decodeTreasure(t, b)
		require.Equal(t, "k", tr.GetKey())
		require.Equal(t, int64(1700000000000000000), tr.GetCreatedAt())
		return tr
	}

	require.Equal(t, ContentTypeVoid, load(legacyRecordZeroLost).GetContentType(), "the old record lost the zero: it loads as void, as before")
	require.Equal(t, ContentTypeVoid, load(legacyRecordVoid).GetContentType())

	seven := load(legacyRecordInt64Seven)
	require.Equal(t, ContentTypeInt64, seven.GetContentType())
	v, err := seven.GetContentInt64()
	require.NoError(t, err)
	require.Equal(t, int64(7), v)

	hello := load(legacyRecordStringHi)
	require.Equal(t, ContentTypeString, hello.GetContentType())
	s, err := hello.GetContentString()
	require.NoError(t, err)
	require.Equal(t, "hello", s)
}

// TestTreasure_NewRecordsDecodeOnOldServers checks the downgrade path: a
// server before v3.19.12 decodes a new record without error and gets what
// it always got (the extra field is ignored; a zero still reads as void
// there).
func TestTreasure_NewRecordsDecodeOnOldServers(t *testing.T) {
	for _, tc := range zeroValueCases() {
		t.Run(tc.name, func(t *testing.T) {
			src := newZeroValueTreasure(tc)
			old := legacyDecode(t, legacyEncode(t, modelOf(src)))
			got := legacyDecode(t, encodeTreasure(t, src))
			got.FileName = nil
			require.Equal(t, old, got)
		})
	}
}

// TestTreasure_WireModelMirrorsModel guards the on-disk struct: every Model
// field must exist in wireModel under the same name and type, or records
// would lose (or misread) that field.
func TestTreasure_WireModelMirrorsModel(t *testing.T) {
	mt := reflect.TypeOf(Model{})
	wt := reflect.TypeOf(wireModel{})
	require.Equal(t, mt.NumField()+1, wt.NumField(), "wireModel = Model + ContentType")
	for i := 0; i < mt.NumField(); i++ {
		f := mt.Field(i)
		wf, ok := wt.FieldByName(f.Name)
		require.True(t, ok, "wireModel lacks Model.%s", f.Name)
		require.Equal(t, f.Type, wf.Type, "wireModel.%s type", f.Name)
	}
	ct, ok := wt.FieldByName("ContentType")
	require.True(t, ok)
	require.Equal(t, reflect.TypeOf(ContentTypeVoid), ct.Type)
}
