package sprite

import (
	"bytes"
	"encoding/base64"
	"image"
	"strings"
	"testing"
)

func solidTile(ts float64, r, g, b byte) Tile {
	buf := make([]byte, TileWidth*TileHeight*3)
	for i := 0; i+2 < len(buf); i += 3 {
		buf[i] = r
		buf[i+1] = g
		buf[i+2] = b
	}
	return Tile{TS: ts, RGB: buf}
}

func TestBuildPackDeterministicAndMultiPage(t *testing.T) {
	tiles := make([]Tile, 105)
	for i := range tiles {
		tiles[i] = solidTile(float64(i*5), byte(i*2), byte(80+i), byte(200-i))
	}

	pack1, m1, err := BuildPack(tiles, TileWidth, TileHeight, MasterCols, MasterRows, MasterWebPQuality)
	if err != nil {
		t.Fatalf("BuildPack 1: %v", err)
	}
	pack2, _, err := BuildPack(tiles, TileWidth, TileHeight, MasterCols, MasterRows, MasterWebPQuality)
	if err != nil {
		t.Fatalf("BuildPack 2: %v", err)
	}
	if !bytes.Equal(pack1, pack2) {
		t.Fatal("USPR output must be byte-for-byte deterministic for CAS hashing")
	}
	if len(m1.Pages) != 2 {
		t.Fatalf("pages = %d, want 2", len(m1.Pages))
	}
	if m1.Pages[0].Cols != 10 || m1.Pages[0].Rows != 10 || m1.Pages[0].Count != 100 {
		t.Fatalf("page 0 meta = %+v", m1.Pages[0])
	}
	// Second page has only 5 tiles -> compact 5x1 WebP instead of mostly-empty 10x10!
	if m1.Pages[1].Cols != 5 || m1.Pages[1].Rows != 1 || m1.Pages[1].Count != 5 {
		t.Fatalf("page 1 meta = %+v, want 5x1 count=5", m1.Pages[1])
	}

	parsed, dataBase, err := ParseHeader(pack1[:min(len(pack1), 65536)])
	if err != nil {
		t.Fatalf("ParseHeader: %v", err)
	}
	if len(parsed.Timestamps) != 105 || dataBase <= 8 {
		t.Fatalf("parsed timestamps=%d dataBase=%d", len(parsed.Timestamps), dataBase)
	}

	// Resample into at most 2 sheets of 4x4 (32 frames max) over 520s duration.
	sheets, err := BuildContactSheets(pack1, 525, SummaryConfig{
		MinIntervalSec: 5,
		Cols:           4,
		Rows:           4,
		MaxSheets:      2,
	})
	if err != nil {
		t.Fatalf("BuildContactSheets: %v", err)
	}
	if len(sheets) != 2 {
		t.Fatalf("contact sheets = %d, want 2", len(sheets))
	}
	if len(sheets[0].Timestamps) != 16 {
		t.Fatalf("sheet 0 tiles = %d, want 16", len(sheets[0].Timestamps))
	}
	b64 := strings.TrimPrefix(sheets[0].DataURI, "data:image/webp;base64,")
	rawWebP, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("decode data uri: %v", err)
	}
	cfg, fmtName, err := image.DecodeConfig(bytes.NewReader(rawWebP))
	if err != nil || fmtName != "webp" || cfg.Width != 1286 || cfg.Height != 798 {
		t.Fatalf("contact sheet config: err=%v fmt=%s %dx%d, want 1286x798 webp (zero-occlusion 4x4 with 18px caption strips + 2px gaps)", err, fmtName, cfg.Width, cfg.Height)
	}
}

func TestSelectFrameIndicesNoCumulativeDriftAndHeaderBounds(t *testing.T) {
	// 302 master tiles at 5s intervals covering 0..1505s over 1509s duration,
	// resampled to maxFrames=288 (step = 1509/288 = 5.2396s). Without ideal-grid
	// anchoring, -0.25s slack accumulated -72s drift and dropped the final 74s.
	ts := make([]float64, 302)
	for i := range ts {
		ts[i] = float64(i * 5)
	}
	picked := SelectFrameIndices(ts, 1509, 5, 288)
	if len(picked) == 0 {
		t.Fatal("expected non-empty picked indices")
	}
	lastPickedTS := ts[picked[len(picked)-1]]
	if lastPickedTS < 1495 {
		t.Fatalf("last picked timestamp = %.1fs, want >= 1495s (no cumulative drift)", lastPickedTS)
	}

	// Corrupt negative page size in USPR header must be rejected cleanly by ParseHeader.
	badJSON := `{"version":1,"tile_w":320,"tile_h":180,"cols":10,"rows":10,"timestamps":[0],"pages":[{"offset":0,"size":-5,"width":320,"height":180,"cols":1,"rows":1,"count":1}]}`
	var buf bytes.Buffer
	buf.WriteString(Magic)
	hdrLen := uint32(len(badJSON))
	buf.Write([]byte{byte(hdrLen >> 24), byte(hdrLen >> 16), byte(hdrLen >> 8), byte(hdrLen)})
	buf.WriteString(badJSON)
	if _, _, err := ParseHeader(buf.Bytes()); err == nil {
		t.Fatal("expected ParseHeader to reject negative PageMeta.Size")
	}
}
