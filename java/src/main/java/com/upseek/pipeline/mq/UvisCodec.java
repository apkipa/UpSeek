package com.upseek.pipeline.mq;

import com.upseek.pipeline.mq.MqMessages.VisualClusterPoint;
import com.upseek.pipeline.mq.MqMessages.VisualInterval;
import java.io.BufferedInputStream;
import java.io.EOFException;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;

/**
 * Exact Java port of Go's UVIS v1 compact little-endian binary codec
 * ({@code golang/internal/queue/uvis.go}, DESIGN_v2 §4.1):
 * Header (16B): "UVIS" + u16(ver=1) + u16(flags=0) + u32(count) + u32(dim)
 * Record (count x): rep_sec(f64) + frame_count(u32) + interval_count(u32) +
 *                   intervals[interval_count x (start_sec f64, end_sec f64)] +
 *                   vector[dim x f32]
 */
public final class UvisCodec {

    public static final String MAGIC = "UVIS";
    public static final int VERSION = 1;
    public static final int HEADER_BYTES = 16;
    public static final int MAX_DIMENSION = 65536;
    public static final int MAX_INTERVALS = 1_000_000;
    public static final long MAX_VISUAL_BIN_BYTES = 1L << 30; // 1 GiB

    public record DecodedVisualPoints(List<VisualClusterPoint> points, int dim) {}

    private UvisCodec() {}

    public static void writeVisualPoints(OutputStream out, List<VisualClusterPoint> points, int dim)
            throws IOException {
        List<VisualClusterPoint> list = points == null ? List.of() : points;
        if (!list.isEmpty() && dim <= 0) {
            dim = list.get(0).vector() == null ? 0 : list.get(0).vector().length;
        }
        if (dim < 0 || dim > MAX_DIMENSION) {
            throw new IllegalArgumentException("uvis: invalid dimension " + dim);
        }
        if (!list.isEmpty() && dim == 0) {
            throw new IllegalArgumentException("uvis: zero dimension with non-zero point count");
        }

        ByteBuffer hdr = ByteBuffer.allocate(HEADER_BYTES).order(ByteOrder.LITTLE_ENDIAN);
        hdr.put(MAGIC.getBytes(StandardCharsets.US_ASCII));
        hdr.putShort((short) VERSION);
        hdr.putShort((short) 0);
        hdr.putInt(list.size());
        hdr.putInt(dim);
        out.write(hdr.array());

        ByteBuffer meta = ByteBuffer.allocate(16).order(ByteOrder.LITTLE_ENDIAN);
        ByteBuffer ivBuf = ByteBuffer.allocate(16).order(ByteOrder.LITTLE_ENDIAN);
        ByteBuffer vecBuf = ByteBuffer.allocate(dim * 4).order(ByteOrder.LITTLE_ENDIAN);

        for (int i = 0; i < list.size(); i++) {
            VisualClusterPoint pt = list.get(i);
            float[] vec = pt.vector() == null ? new float[0] : pt.vector();
            if (vec.length != dim) {
                throw new IllegalArgumentException(
                        "uvis: point " + i + " vector len " + vec.length + " != dim " + dim);
            }
            if (!Double.isFinite(pt.repSec())) {
                throw new IllegalArgumentException("uvis: point " + i + " non-finite rep_sec");
            }
            List<VisualInterval> ivs = pt.intervals() == null ? List.of() : pt.intervals();
            meta.clear();
            meta.putDouble(pt.repSec());
            meta.putInt(Math.max(0, pt.frameCount()));
            meta.putInt(ivs.size());
            out.write(meta.array());

            for (int k = 0; k < ivs.size(); k++) {
                VisualInterval iv = ivs.get(k);
                if (!Double.isFinite(iv.startSec()) || !Double.isFinite(iv.endSec())) {
                    throw new IllegalArgumentException(
                            "uvis: point " + i + " interval " + k + " non-finite timestamp");
                }
                ivBuf.clear();
                ivBuf.putDouble(iv.startSec());
                ivBuf.putDouble(iv.endSec());
                out.write(ivBuf.array());
            }

            if (dim > 0) {
                vecBuf.clear();
                for (int j = 0; j < dim; j++) {
                    if (!Float.isFinite(vec[j])) {
                        throw new IllegalArgumentException(
                                "uvis: point " + i + " vector[" + j + "] is non-finite");
                    }
                    vecBuf.putFloat(vec[j]);
                }
                out.write(vecBuf.array());
            }
        }
    }

    public static DecodedVisualPoints readVisualPoints(InputStream rawIn, long limitBytes) throws IOException {
        CountingInputStream cin = new CountingInputStream(new BufferedInputStream(rawIn, 256 * 1024), limitBytes);

        byte[] hdrBytes = readExact(cin, HEADER_BYTES);
        String magic = new String(hdrBytes, 0, 4, StandardCharsets.US_ASCII);
        if (!MAGIC.equals(magic)) {
            throw new IllegalArgumentException("uvis: bad magic \"" + magic + "\"");
        }
        ByteBuffer hdr = ByteBuffer.wrap(hdrBytes).order(ByteOrder.LITTLE_ENDIAN);
        int ver = Short.toUnsignedInt(hdr.getShort(4));
        if (ver != VERSION) {
            throw new IllegalArgumentException("uvis: unsupported version " + ver);
        }
        long count = Integer.toUnsignedLong(hdr.getInt(8));
        long dimLong = Integer.toUnsignedLong(hdr.getInt(12));
        if (dimLong > MAX_DIMENSION) {
            throw new IllegalArgumentException("uvis: invalid dimension " + dimLong);
        }
        int dim = (int) dimLong;
        if (count > 0 && dim == 0) {
            throw new IllegalArgumentException("uvis: zero dimension with non-zero point count");
        }

        long minRecordBytes = 16L + dimLong * 4L;
        if (limitBytes > 0 && (count > limitBytes / Math.max(1L, minRecordBytes)
                || HEADER_BYTES + count * minRecordBytes > limitBytes)) {
            throw new IllegalArgumentException(
                    "uvis: declared payload (" + count + " points x " + minRecordBytes + "B) exceeds "
                            + limitBytes + " bytes");
        }

        List<VisualClusterPoint> points = new ArrayList<>((int) Math.min(count, 65536L));
        byte[] metaBytes = new byte[16];
        byte[] ivBytes = new byte[16];
        byte[] vecBytes = new byte[dim * 4];

        for (long i = 0; i < count; i++) {
            readExactInto(cin, metaBytes);
            ByteBuffer mb = ByteBuffer.wrap(metaBytes).order(ByteOrder.LITTLE_ENDIAN);
            double repSec = mb.getDouble(0);
            if (!Double.isFinite(repSec)) {
                throw new IllegalArgumentException("uvis: point " + i + " non-finite rep_sec");
            }
            int frameCount = mb.getInt(8);
            long ivCount = Integer.toUnsignedLong(mb.getInt(12));
            if (ivCount > MAX_INTERVALS) {
                throw new IllegalArgumentException(
                        "uvis: point " + i + " interval_count " + ivCount + " exceeds limit");
            }
            if (limitBytes > 0 && cin.bytesRead() + ivCount * 16L + dimLong * 4L > limitBytes) {
                throw new IllegalArgumentException("uvis: stream exceeds " + limitBytes + " bytes");
            }

            List<VisualInterval> intervals = new ArrayList<>((int) Math.min(ivCount, 1024L));
            for (long j = 0; j < ivCount; j++) {
                readExactInto(cin, ivBytes);
                ByteBuffer ib = ByteBuffer.wrap(ivBytes).order(ByteOrder.LITTLE_ENDIAN);
                double startSec = ib.getDouble(0);
                double endSec = ib.getDouble(8);
                if (!Double.isFinite(startSec) || !Double.isFinite(endSec)) {
                    throw new IllegalArgumentException(
                            "uvis: point " + i + " interval " + j + " non-finite timestamp");
                }
                intervals.add(new VisualInterval(startSec, endSec));
            }

            float[] vec = new float[dim];
            if (dim > 0) {
                readExactInto(cin, vecBytes);
                ByteBuffer vb = ByteBuffer.wrap(vecBytes).order(ByteOrder.LITTLE_ENDIAN);
                for (int j = 0; j < dim; j++) {
                    float v = vb.getFloat(j * 4);
                    if (!Float.isFinite(v)) {
                        throw new IllegalArgumentException(
                                "uvis: point " + i + " vector[" + j + "] is non-finite");
                    }
                    vec[j] = v;
                }
            }
            points.add(new VisualClusterPoint("", vec, frameCount, repSec, intervals));
        }

        int trailing = cin.read();
        if (trailing != -1) {
            throw new IllegalArgumentException("uvis: trailing bytes after point stream");
        }
        return new DecodedVisualPoints(points, dim);
    }

    private static byte[] readExact(InputStream in, int len) throws IOException {
        byte[] buf = new byte[len];
        readExactInto(in, buf);
        return buf;
    }

    private static void readExactInto(InputStream in, byte[] buf) throws IOException {
        int off = 0;
        while (off < buf.length) {
            int n = in.read(buf, off, buf.length - off);
            if (n < 0) {
                throw new EOFException("uvis: unexpected EOF");
            }
            off += n;
        }
    }

    private static final class CountingInputStream extends InputStream {
        private final InputStream delegate;
        private final long limit;
        private long read;

        CountingInputStream(InputStream delegate, long limit) {
            this.delegate = delegate;
            this.limit = limit;
        }

        long bytesRead() {
            return read;
        }

        @Override
        public int read() throws IOException {
            int b = delegate.read();
            if (b >= 0) {
                read++;
                checkLimit();
            }
            return b;
        }

        @Override
        public int read(byte[] b, int off, int len) throws IOException {
            int n = delegate.read(b, off, len);
            if (n > 0) {
                read += n;
                checkLimit();
            }
            return n;
        }

        private void checkLimit() {
            if (limit > 0 && read > limit) {
                throw new IllegalArgumentException("uvis: stream exceeds " + limit + " bytes");
            }
        }
    }
}
