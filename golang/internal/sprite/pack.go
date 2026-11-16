// Package sprite packs and resamples multi-page WebP sprite sheets inside the
// deterministic USPR single-blob container (DESIGN_v2 §4.3, §6.4).
package sprite

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"upseek/internal/imageio"
)

const (
	Magic         = "USPR"
	FormatVersion = 1

	TileWidth  = 320
	TileHeight = 180

	MasterCols                  = 10
	MasterRows                  = 10
	DefaultMasterMinIntervalSec = 5
	DefaultMasterMaxSheets      = 18
	MasterWebPQuality           = 75

	DefaultSummaryMinIntervalSec = 5
	DefaultSummaryCols           = 4
	DefaultSummaryRows           = 4
	DefaultSummaryMaxSheets      = 18
	SummaryWebPQuality           = 78

	MaxHeaderBytes = 256 << 10 // 256 KiB ceiling on JSON manifest
)

var (
	ErrBadMagic      = errors.New("sprite: invalid USPR magic")
	ErrTruncatedPack = errors.New("sprite: truncated USPR container")
	ErrHeaderTooBig  = errors.New("sprite: manifest header exceeds limit")
)

// Tile is one RGB24 frame of size TileW x TileH at presentation timestamp TS.
type Tile struct {
	TS  float64
	RGB []byte
}

// PageMeta describes one WebP grid page concatenated after the USPR header.
// Offset is relative to the end of the JSON header (dataBase = 8 + headerLen).
type PageMeta struct {
	Offset int64 `json:"offset"`
	Size   int64 `json:"size"`
	Width  int   `json:"width"`
	Height int   `json:"height"`
	Cols   int   `json:"cols"`
	Rows   int   `json:"rows"`
	Count  int   `json:"count"`
}

// Manifest is the JSON metadata header stored at the front of a USPR blob and
// served directly by GET /api/v1/videos/:id/sprite.
type Manifest struct {
	Version    int        `json:"version"`
	TileW      int        `json:"tile_w"`
	TileH      int        `json:"tile_h"`
	Cols       int        `json:"cols"`
	Rows       int        `json:"rows"`
	Timestamps []float64  `json:"timestamps"`
	Pages      []PageMeta `json:"pages"`
}

// SummaryConfig controls dynamic Contact Sheet resampling for Vision LLMs.
type SummaryConfig struct {
	MinIntervalSec int
	Cols           int
	Rows           int
	MaxSheets      int
}

// ContactSheet is one resampled grid image (data:image/webp;base64,...) and the
// ordered presentation timestamps of its tiles (left-to-right, top-to-bottom).
type ContactSheet struct {
	DataURI    string
	Cols       int
	Rows       int
	Timestamps []float64
}

// BuildPack assembles tiles into cols x rows WebP sheets and serializes a
// deterministic USPR container: "USPR" + uint32BE(len(json)) + json + webp_pages.
func BuildPack(tiles []Tile, tileW, tileH, cols, rows int, quality float32) ([]byte, Manifest, error) {
	if len(tiles) == 0 {
		return nil, Manifest{}, errors.New("sprite: cannot build pack from zero tiles")
	}
	if tileW <= 0 || tileH <= 0 || cols <= 0 || rows <= 0 {
		return nil, Manifest{}, errors.New("sprite: invalid grid geometry")
	}

	perPage := cols * rows
	numPages := (len(tiles) + perPage - 1) / perPage
	timestamps := make([]float64, len(tiles))
	pages := make([]PageMeta, 0, numPages)
	pageBlobs := make([][]byte, 0, numPages)

	var runningOffset int64
	for p := 0; p < numPages; p++ {
		start := p * perPage
		end := min(len(tiles), start+perPage)
		slice := tiles[start:end]
		count := len(slice)

		pCols := min(cols, count)
		pRows := (count + cols - 1) / cols
		if count < cols {
			pRows = 1
		}
		sheetW := pCols * tileW
		sheetH := pRows * tileH

		canvas := makeDarkCanvas(sheetW, sheetH)
		for i, t := range slice {
			timestamps[start+i] = t.TS
			if len(t.RGB) < tileW*tileH*3 {
				return nil, Manifest{}, fmt.Errorf("sprite: tile %d RGB buffer too short", start+i)
			}
			cx := i % pCols
			cy := i / pCols
			blitRGB(canvas, sheetW, cx*tileW, cy*tileH, t.RGB, tileW, tileH)
		}

		webpBytes, err := imageio.EncodeWebPRGB(canvas, sheetW, sheetH, sheetW*3, quality)
		if err != nil {
			return nil, Manifest{}, fmt.Errorf("sprite: encode page %d: %w", p, err)
		}
		sz := int64(len(webpBytes))
		pages = append(pages, PageMeta{
			Offset: runningOffset,
			Size:   sz,
			Width:  sheetW,
			Height: sheetH,
			Cols:   pCols,
			Rows:   pRows,
			Count:  count,
		})
		pageBlobs = append(pageBlobs, webpBytes)
		runningOffset += sz
	}

	manifest := Manifest{
		Version:    FormatVersion,
		TileW:      tileW,
		TileH:      tileH,
		Cols:       cols,
		Rows:       rows,
		Timestamps: timestamps,
		Pages:      pages,
	}
	hdrJSON, err := json.Marshal(manifest)
	if err != nil {
		return nil, Manifest{}, err
	}
	if len(hdrJSON) > MaxHeaderBytes {
		return nil, Manifest{}, ErrHeaderTooBig
	}

	var buf bytes.Buffer
	buf.Grow(8 + len(hdrJSON) + int(runningOffset))
	buf.WriteString(Magic)
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(hdrJSON)))
	buf.Write(lenBuf[:])
	buf.Write(hdrJSON)
	for _, b := range pageBlobs {
		buf.Write(b)
	}
	return buf.Bytes(), manifest, nil
}

// InspectHeaderLen validates the 8-byte USPR preamble and returns the total
// header byte length (8 + manifestLen).
func InspectHeaderLen(prefix []byte) (int64, error) {
	if len(prefix) < 8 {
		return 0, ErrTruncatedPack
	}
	if string(prefix[:4]) != Magic {
		return 0, ErrBadMagic
	}
	hdrLen := binary.BigEndian.Uint32(prefix[4:8])
	if hdrLen == 0 || hdrLen > MaxHeaderBytes {
		return 0, ErrHeaderTooBig
	}
	return 8 + int64(hdrLen), nil
}

// ParseHeader decodes the USPR manifest from prefix and returns (manifest, dataBaseOffset).
func ParseHeader(prefix []byte) (Manifest, int64, error) {
	totalHdr, err := InspectHeaderLen(prefix)
	if err != nil {
		return Manifest{}, 0, err
	}
	if int64(len(prefix)) < totalHdr {
		return Manifest{}, totalHdr, ErrTruncatedPack
	}
	var m Manifest
	if err := json.Unmarshal(prefix[8:totalHdr], &m); err != nil {
		return Manifest{}, 0, fmt.Errorf("sprite: parse manifest: %w", err)
	}
	if m.Version != FormatVersion {
		return Manifest{}, 0, fmt.Errorf("sprite: unsupported USPR version %d", m.Version)
	}
	if m.TileW <= 0 || m.TileW > 1024 || m.TileH <= 0 || m.TileH > 1024 ||
		m.Cols <= 0 || m.Cols > 64 || m.Rows <= 0 || m.Rows > 64 {
		return Manifest{}, 0, errors.New("sprite: invalid manifest geometry")
	}
	for i, pm := range m.Pages {
		if pm.Offset < 0 || pm.Size <= 0 ||
			pm.Cols <= 0 || pm.Cols > m.Cols ||
			pm.Rows <= 0 || pm.Rows > m.Rows ||
			pm.Width <= 0 || pm.Height <= 0 ||
			pm.Offset > math.MaxInt64-totalHdr ||
			pm.Size > math.MaxInt64-(totalHdr+pm.Offset) {
			return Manifest{}, 0, fmt.Errorf("sprite: invalid page %d metadata", i)
		}
	}
	return m, totalHdr, nil
}

// SelectFrameIndices chooses monotonic frame indices from timestamps[] honouring
// step = max(minIntervalSec, span / maxFrames) and capping at maxFrames.
// Target times are anchored to the ideal grid (k * step) rather than lastTS so
// the 0.25s keyframe tolerance never accumulates drift across long videos.
func SelectFrameIndices(timestamps []float64, durationSec float64, minIntervalSec, maxFrames int) []int {
	if len(timestamps) == 0 || maxFrames <= 0 {
		return nil
	}
	if minIntervalSec < 1 {
		minIntervalSec = 1
	}
	span := durationSec
	if last := timestamps[len(timestamps)-1]; last > span {
		span = last
	}
	step := math.Max(float64(minIntervalSec), span/float64(maxFrames))

	picked := make([]int, 0, min(len(timestamps), maxFrames))
	lastTS := -1e9
	for i, ts := range timestamps {
		idealTarget := float64(len(picked))*step - 0.25
		if len(picked) == 0 || (ts > lastTS+0.05 && ts >= idealTarget) {
			picked = append(picked, i)
			lastTS = ts
			if len(picked) >= maxFrames {
				break
			}
		}
	}
	return picked
}

// BuildContactSheets resamples a USPR master pack into cols x rows Contact Sheets
// with per-tile timestamp badges for Vision LLM consumption.
func BuildContactSheets(pack []byte, durationSec float64, cfg SummaryConfig) ([]ContactSheet, error) {
	if cfg.MaxSheets <= 0 {
		return nil, nil
	}
	cols := cfg.Cols
	if cols <= 0 || cols > 16 {
		cols = DefaultSummaryCols
	}
	rows := cfg.Rows
	if rows <= 0 || rows > 16 {
		rows = DefaultSummaryRows
	}
	minInt := cfg.MinIntervalSec
	if minInt <= 0 {
		minInt = DefaultSummaryMinIntervalSec
	}

	m, dataBase, err := ParseHeader(pack)
	if err != nil {
		return nil, err
	}
	maxFrames := cols * rows * cfg.MaxSheets
	indices := SelectFrameIndices(m.Timestamps, durationSec, minInt, maxFrames)
	if len(indices) == 0 {
		return nil, nil
	}

	perMasterPage := m.Cols * m.Rows
	// SelectFrameIndices returns strictly ascending indices, so pIdx is monotonic:
	// caching only the active page avoids holding 18~36 decoded 17MB sheets in RAM.
	cachedPageIdx := -1
	var cachedPage decodedPage
	packDataLen := int64(len(pack)) - dataBase
	if packDataLen < 0 {
		return nil, ErrTruncatedPack
	}

	getTileRGB := func(globalIdx int) ([]byte, error) {
		pIdx := globalIdx / perMasterPage
		localIdx := globalIdx % perMasterPage
		if pIdx < 0 || pIdx >= len(m.Pages) {
			return nil, fmt.Errorf("sprite: tile %d out of page bounds", globalIdx)
		}
		if cachedPageIdx != pIdx {
			pm := m.Pages[pIdx]
			if pm.Offset < 0 || pm.Size <= 0 || pm.Offset > packDataLen || pm.Size > packDataLen-pm.Offset {
				return nil, ErrTruncatedPack
			}
			start := dataBase + pm.Offset
			end := start + pm.Size
			rgb, w, h, derr := imageio.DecodeWebPRGB(pack[start:end])
			if derr != nil {
				return nil, fmt.Errorf("sprite: decode master page %d: %w", pIdx, derr)
			}
			cachedPage = decodedPage{rgb: rgb, w: w, h: h, cols: pm.Cols}
			cachedPageIdx = pIdx
		}
		if cachedPage.cols <= 0 {
			return nil, errors.New("sprite: zero page cols")
		}
		tx := (localIdx % cachedPage.cols) * m.TileW
		ty := (localIdx / cachedPage.cols) * m.TileH
		if tx+m.TileW > cachedPage.w || ty+m.TileH > cachedPage.h {
			return nil, errors.New("sprite: tile crop exceeds page dimensions")
		}
		return cropRGB(cachedPage.rgb, cachedPage.w, tx, ty, m.TileW, m.TileH), nil
	}

	perSheet := cols * rows
	numSheets := (len(indices) + perSheet - 1) / perSheet
	out := make([]ContactSheet, 0, numSheets)

	const (
		captionH = 18
		gridGap  = 2
	)
	cellH := m.TileH + captionH
	useHours := durationSec >= 3600 || (len(m.Timestamps) > 0 && m.Timestamps[len(m.Timestamps)-1] >= 3600)

	for s := 0; s < numSheets; s++ {
		sub := indices[s*perSheet : min(len(indices), (s+1)*perSheet)]
		sCols := min(cols, len(sub))
		sRows := (len(sub) + cols - 1) / cols
		if len(sub) < cols {
			sRows = 1
		}
		sheetW := sCols*m.TileW + (sCols-1)*gridGap
		sheetH := sRows*cellH + (sRows-1)*gridGap
		canvas := makeSolidCanvas(sheetW, sheetH, 0x24, 0x26, 0x2B)
		tsList := make([]float64, 0, len(sub))

		for i, gIdx := range sub {
			tileRGB, terr := getTileRGB(gIdx)
			if terr != nil {
				return nil, terr
			}
			ts := m.Timestamps[gIdx]
			cx := i % sCols
			cy := i / sCols
			dstX := cx * (m.TileW + gridGap)
			dstY := cy * (cellH + gridGap)
			// Copy full 320x180 video tile untouched (0% frame occlusion), then render
			// the MM:SS / HH:MM:SS timecode into an external 18px black caption bar.
			blitRGB(canvas, sheetW, dstX, dstY, tileRGB, m.TileW, m.TileH)
			drawCaptionBar(canvas, sheetW, dstX, dstY+m.TileH, m.TileW, captionH, ts, useHours)
			tsList = append(tsList, ts)
		}

		webpBytes, werr := imageio.EncodeWebPRGB(canvas, sheetW, sheetH, sheetW*3, SummaryWebPQuality)
		if werr != nil {
			return nil, werr
		}
		out = append(out, ContactSheet{
			DataURI:    "data:image/webp;base64," + base64.StdEncoding.EncodeToString(webpBytes),
			Cols:       sCols,
			Rows:       sRows,
			Timestamps: tsList,
		})
	}
	return out, nil
}

type decodedPage struct {
	rgb  []byte
	w, h int
	cols int
}

func makeDarkCanvas(w, h int) []byte {
	return makeSolidCanvas(w, h, 0x12, 0x12, 0x14)
}

func makeSolidCanvas(w, h int, r, g, b byte) []byte {
	buf := make([]byte, w*h*3)
	for i := 0; i+2 < len(buf); i += 3 {
		buf[i] = r
		buf[i+1] = g
		buf[i+2] = b
	}
	return buf
}

func blitRGB(dst []byte, dstW, dstX, dstY int, src []byte, srcW, srcH int) {
	for y := 0; y < srcH; y++ {
		dOff := ((dstY+y)*dstW + dstX) * 3
		sOff := y * srcW * 3
		copy(dst[dOff:dOff+srcW*3], src[sOff:sOff+srcW*3])
	}
}

func cropRGB(src []byte, srcW, x, y, w, h int) []byte {
	out := make([]byte, w*h*3)
	for row := 0; row < h; row++ {
		sOff := ((y+row)*srcW + x) * 3
		dOff := row * w * 3
		copy(out[dOff:dOff+w*3], src[sOff:sOff+w*3])
	}
	return out
}

// 5x7 pixel glyphs (scale 2x -> 10x14 crisp digits) for external caption strips.
var glyphs5x7 = map[byte][7]uint8{
	'0': {0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E},
	'1': {0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'2': {0x0E, 0x11, 0x01, 0x02, 0x04, 0x08, 0x1F},
	'3': {0x1F, 0x02, 0x04, 0x02, 0x01, 0x11, 0x0E},
	'4': {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02},
	'5': {0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E},
	'6': {0x06, 0x08, 0x10, 0x1E, 0x11, 0x11, 0x0E},
	'7': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E},
	'9': {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x02, 0x0C},
	':': {0x00, 0x0C, 0x0C, 0x00, 0x0C, 0x0C, 0x00},
	's': {0x00, 0x0F, 0x10, 0x0E, 0x01, 0x1E, 0x00},
	' ': {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
}

func formatBadgeLabel(ts float64, useHours bool) string {
	sec := int(math.Round(max(0.0, ts)))
	if useHours || sec >= 3600 {
		return fmt.Sprintf("%02d:%02d:%02d", sec/3600, (sec%3600)/60, sec%60)
	}
	return fmt.Sprintf("%02d:%02d", sec/60, sec%60)
}

func drawCaptionBar(canvas []byte, canvasW, x0, y0, barW, barH int, ts float64, useHours bool) {
	// Fill external strip beneath the tile with near-pure black (#0a0b0d).
	for y := y0; y < y0+barH; y++ {
		for x := x0; x < x0+barW; x++ {
			off := (y*canvasW + x) * 3
			canvas[off] = 0x0A
			canvas[off+1] = 0x0B
			canvas[off+2] = 0x0D
		}
	}

	label := formatBadgeLabel(ts, useHours)
	const (
		scale = 2
		gw    = 5 * scale
		gh    = 7 * scale
		gap   = 1 * scale
	)
	textW := len(label)*(gw+gap) - gap
	if textW+8 > barW || gh > barH {
		return
	}
	cx := x0 + 8
	cy := y0 + (barH-gh)/2

	for i := 0; i < len(label); i++ {
		glyph, ok := glyphs5x7[label[i]]
		if ok {
			for row := 0; row < 7; row++ {
				bits := glyph[row]
				for col := 0; col < 5; col++ {
					if (bits>>(4-col))&1 == 0 {
						continue
					}
					for dy := 0; dy < scale; dy++ {
						for dx := 0; dx < scale; dx++ {
							px := cx + col*scale + dx
							py := cy + row*scale + dy
							off := (py*canvasW + px) * 3
							canvas[off] = 255
							canvas[off+1] = 255
							canvas[off+2] = 255
						}
					}
				}
			}
		}
		cx += gw + gap
	}
}
