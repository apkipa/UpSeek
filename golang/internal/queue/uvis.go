package queue

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
)

const (
	UVISMagic        = "UVIS"
	UVISVersion      = 1
	uvisHeaderBytes  = 16
	maxUVISDimension = 65536
	maxUVISIntervals = 1_000_000
)

func isFinite64(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func isFinite32(v float32) bool {
	return isFinite64(float64(v))
}

// WriteVisualPoints encodes clustered visual points in the compact UVIS v1
// little-endian binary stream (DESIGN_v2 §4.1):
//   Header (16B): "UVIS" + uint16(ver=1) + uint16(flags=0) + uint32(count) + uint32(dim)
//   Record (count×): rep_sec(f64) + frame_count(u32) + interval_count(u32) +
//                    intervals[interval_count × (start_sec f64, end_sec f64)] +
//                    vector[dim × f32]
func WriteVisualPoints(w io.Writer, points []VisualClusterPoint, dim int) error {
	if len(points) > 0 && dim <= 0 {
		dim = len(points[0].Vector)
	}
	if dim < 0 || dim > maxUVISDimension {
		return fmt.Errorf("uvis: invalid dimension %d", dim)
	}
	if len(points) > 0 && dim == 0 {
		return errors.New("uvis: zero dimension with non-zero point count")
	}

	var hdr [uvisHeaderBytes]byte
	copy(hdr[0:4], UVISMagic)
	binary.LittleEndian.PutUint16(hdr[4:6], UVISVersion)
	binary.LittleEndian.PutUint16(hdr[6:8], 0)
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(len(points)))
	binary.LittleEndian.PutUint32(hdr[12:16], uint32(dim))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}

	vecBuf := make([]byte, dim*4)
	var meta [16]byte
	var ivBuf [16]byte

	for i := range points {
		pt := &points[i]
		if len(pt.Vector) != dim {
			return fmt.Errorf("uvis: point %d vector len %d != dim %d", i, len(pt.Vector), dim)
		}
		if !isFinite64(pt.RepSec) {
			return fmt.Errorf("uvis: point %d non-finite rep_sec", i)
		}
		binary.LittleEndian.PutUint64(meta[0:8], math.Float64bits(pt.RepSec))
		binary.LittleEndian.PutUint32(meta[8:12], uint32(max(0, pt.FrameCount)))
		binary.LittleEndian.PutUint32(meta[12:16], uint32(len(pt.Intervals)))
		if _, err := w.Write(meta[:]); err != nil {
			return err
		}
		for k, iv := range pt.Intervals {
			if !isFinite64(iv.StartSec) || !isFinite64(iv.EndSec) {
				return fmt.Errorf("uvis: point %d interval %d non-finite timestamp", i, k)
			}
			binary.LittleEndian.PutUint64(ivBuf[0:8], math.Float64bits(iv.StartSec))
			binary.LittleEndian.PutUint64(ivBuf[8:16], math.Float64bits(iv.EndSec))
			if _, err := w.Write(ivBuf[:]); err != nil {
				return err
			}
		}
		for j, v := range pt.Vector {
			if !isFinite32(v) {
				return fmt.Errorf("uvis: point %d vector[%d] is non-finite", i, j)
			}
			binary.LittleEndian.PutUint32(vecBuf[j*4:], math.Float32bits(v))
		}
		if len(vecBuf) > 0 {
			if _, err := w.Write(vecBuf); err != nil {
				return err
			}
		}
	}
	return nil
}

// WriteVisualPointsFile writes points to path in UVIS v1 binary format.
func WriteVisualPointsFile(path string, points []VisualClusterPoint, dim int) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 256<<10)
	if err := WriteVisualPoints(bw, points, dim); err != nil {
		_ = f.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

type boundedReader struct {
	r        io.Reader
	limit    int64
	read     int64
	exceeded bool
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.limit > 0 {
		rem := b.limit - b.read
		if rem <= 0 {
			// Probe 1 byte so exact-limit streams return io.EOF cleanly while any
			// trailing byte beyond limit flags exceeded.
			var probe [1]byte
			n, err := b.r.Read(probe[:])
			if n > 0 {
				b.read += int64(n)
				b.exceeded = true
				return 0, fmt.Errorf("uvis: stream exceeds %d bytes", b.limit)
			}
			return 0, err
		}
		if rem < math.MaxInt64 && int64(len(p)) > rem+1 {
			p = p[:rem+1]
		}
	}
	n, err := b.r.Read(p)
	before := b.read
	b.read += int64(n)
	if b.limit > 0 && b.read > b.limit {
		b.exceeded = true
		return int(b.limit - before), fmt.Errorf("uvis: stream exceeds %d bytes", b.limit)
	}
	return n, err
}

// ReadVisualPoints decodes a UVIS v1 binary stream while enforcing limitBytes
// against both stream reads and header allocation counts.
func ReadVisualPoints(r io.Reader, limitBytes int64) ([]VisualClusterPoint, int, error) {
	br := &boundedReader{r: r, limit: limitBytes}
	bufr := bufio.NewReaderSize(br, 256<<10)
	wrapErr := func(err error) error {
		if br.exceeded {
			return fmt.Errorf("uvis: stream exceeds %d bytes", limitBytes)
		}
		return fmt.Errorf("uvis: %w", err)
	}

	var hdr [uvisHeaderBytes]byte
	if _, err := io.ReadFull(bufr, hdr[:]); err != nil {
		return nil, 0, wrapErr(err)
	}
	if string(hdr[0:4]) != UVISMagic {
		return nil, 0, fmt.Errorf("uvis: bad magic %q", string(hdr[0:4]))
	}
	ver := binary.LittleEndian.Uint16(hdr[4:6])
	if ver != UVISVersion {
		return nil, 0, fmt.Errorf("uvis: unsupported version %d", ver)
	}
	count := binary.LittleEndian.Uint32(hdr[8:12])
	dim := int(binary.LittleEndian.Uint32(hdr[12:16]))
	if dim < 0 || dim > maxUVISDimension {
		return nil, 0, fmt.Errorf("uvis: invalid dimension %d", dim)
	}
	if count > 0 && dim == 0 {
		return nil, 0, errors.New("uvis: zero dimension with non-zero point count")
	}

	minRecordBytes := int64(16) + int64(dim)*4
	if limitBytes > 0 && int64(uvisHeaderBytes)+int64(count)*minRecordBytes > limitBytes {
		return nil, 0, fmt.Errorf("uvis: declared payload (%d points × %dB) exceeds %d bytes", count, minRecordBytes, limitBytes)
	}

	points := make([]VisualClusterPoint, 0, min(int(count), 65536))
	vecBuf := make([]byte, dim*4)
	var meta [16]byte
	var ivBuf [16]byte

	for i := uint32(0); i < count; i++ {
		if _, err := io.ReadFull(bufr, meta[:]); err != nil {
			return nil, 0, wrapErr(err)
		}
		repSec := math.Float64frombits(binary.LittleEndian.Uint64(meta[0:8]))
		if !isFinite64(repSec) {
			return nil, 0, fmt.Errorf("uvis: point %d non-finite rep_sec", i)
		}
		frameCount := int(binary.LittleEndian.Uint32(meta[8:12]))
		ivCount := binary.LittleEndian.Uint32(meta[12:16])
		if ivCount > maxUVISIntervals {
			return nil, 0, fmt.Errorf("uvis: point %d interval_count %d exceeds limit", i, ivCount)
		}
		// Subtract bufio lookahead already prefetched from br so we check logical
		// stream position rather than double-counting buffered bytes.
		consumed := br.read - int64(bufr.Buffered())
		if limitBytes > 0 && consumed+int64(ivCount)*16+int64(dim)*4 > limitBytes {
			return nil, 0, fmt.Errorf("uvis: stream exceeds %d bytes", limitBytes)
		}

		intervals := make([]VisualInterval, ivCount)
		for j := uint32(0); j < ivCount; j++ {
			if _, err := io.ReadFull(bufr, ivBuf[:]); err != nil {
				return nil, 0, wrapErr(err)
			}
			sSec := math.Float64frombits(binary.LittleEndian.Uint64(ivBuf[0:8]))
			eSec := math.Float64frombits(binary.LittleEndian.Uint64(ivBuf[8:16]))
			if !isFinite64(sSec) || !isFinite64(eSec) {
				return nil, 0, fmt.Errorf("uvis: point %d interval %d non-finite timestamp", i, j)
			}
			intervals[j] = VisualInterval{StartSec: sSec, EndSec: eSec}
		}

		var vec []float32
		if dim > 0 {
			if _, err := io.ReadFull(bufr, vecBuf); err != nil {
				return nil, 0, wrapErr(err)
			}
			vec = make([]float32, dim)
			for j := range vec {
				v := math.Float32frombits(binary.LittleEndian.Uint32(vecBuf[j*4:]))
				if !isFinite32(v) {
					return nil, 0, fmt.Errorf("uvis: point %d vector[%d] is non-finite", i, j)
				}
				vec[j] = v
			}
		}

		points = append(points, VisualClusterPoint{
			Vector:     vec,
			FrameCount: frameCount,
			RepSec:     repSec,
			Intervals:  intervals,
		})
	}

	var extra [1]byte
	if n, err := bufr.Read(extra[:]); n > 0 {
		return nil, 0, errors.New("uvis: trailing bytes after point stream")
	} else if err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, wrapErr(err)
	}
	return points, dim, nil
}
