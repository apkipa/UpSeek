package com.upseek.search;

import com.upseek.core.UrlRules;
import com.upseek.search.SearchModels.Anchor;
import com.upseek.search.SearchModels.SubtitleDoc;
import com.upseek.search.SearchModels.SubtitleSegment;
import java.io.BufferedReader;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.text.Normalizer;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

/**
 * Exact Java port of Go's {@code internal/search/normalize.go} and {@code doc.go}:
 * NFKC, case folding, OpenCC single-char TS mapping, CJK-aware punctuation/whitespace
 * compaction, silence/speaker sentinel padding, and cue anchor indexing.
 */
public final class SubtitleNorm {

    public static final int CURRENT_NORM_VERSION = 2;
    public static final int MAX_QUERY_RUNES = 64;
    static final int GAP_MAX = 20;
    private static final long SILENCE_BREAK_MS = 2000L;

    private static final Map<Integer, Integer> TS_MAP = loadTsMap();

    private SubtitleNorm() {}

    private static Map<Integer, Integer> loadTsMap() {
        Map<Integer, Integer> map = new HashMap<>(4096);
        try (InputStream in = SubtitleNorm.class.getResourceAsStream("/opencc/TSCharacters.txt")) {
            if (in == null) {
                return Map.of();
            }
            try (BufferedReader br = new BufferedReader(new InputStreamReader(in, StandardCharsets.UTF_8))) {
                String line;
                while ((line = br.readLine()) != null) {
                    line = line.trim();
                    if (line.isEmpty() || line.startsWith("#")) {
                        continue;
                    }
                    String[] parts = line.split("\t");
                    if (parts.length < 2) {
                        continue;
                    }
                    int[] src = parts[0].trim().codePoints().toArray();
                    String[] dstCandidates = parts[1].trim().split("\\s+");
                    if (src.length != 1 || dstCandidates.length == 0 || dstCandidates[0].isEmpty()) {
                        continue;
                    }
                    int[] dst = dstCandidates[0].codePoints().toArray();
                    if (dst.length != 1 || src[0] == dst[0]) {
                        continue;
                    }
                    map.put(src[0], dst[0]);
                }
            }
        } catch (Exception ignored) {
            return Map.of();
        }
        return Map.copyOf(map);
    }

    public static String normalize(String s) {
        if (s == null || s.isEmpty()) {
            return "";
        }
        int[] runes = s.codePoints().toArray();
        for (int i = 0; i < runes.length; i++) {
            int r = runes[i];
            if (r == '“' || r == '”') {
                runes[i] = '"';
            } else if (r == '‘' || r == '’') {
                runes[i] = '\'';
            }
        }

        StringBuilder spaced = new StringBuilder(runes.length);
        for (int i = 0; i < runes.length; i++) {
            int r = runes[i];
            if (isPunctAt(runes, i, r)) {
                spaced.append(' ');
            } else {
                spaced.appendCodePoint(r);
            }
        }
        String nfkc = Normalizer.normalize(spaced.toString(), Normalizer.Form.NFKC);

        int[] nfkcRunes = nfkc.codePoints().toArray();
        int[] out = new int[nfkcRunes.length];
        for (int i = 0; i < nfkcRunes.length; i++) {
            int r = Character.toLowerCase(nfkcRunes[i]);
            Integer mapped = TS_MAP.get(r);
            if (mapped != null) {
                r = mapped;
            }
            if (r == '“' || r == '”') {
                r = '"';
            } else if (r == '‘' || r == '’') {
                r = '\'';
            }
            out[i] = r;
        }

        int[] compact = new int[out.length];
        int len = 0;
        for (int i = 0; i < out.length; i++) {
            int r = out[i];
            if (r != ' ') {
                compact[len++] = r;
                continue;
            }
            int prev = prevNonSpace(out, i);
            int next = nextNonSpace(out, i);
            if (prev < 0 || next < 0) {
                continue;
            }
            if (isCjk(out[prev]) || isCjk(out[next])) {
                continue;
            }
            if (len > 0 && compact[len - 1] == ' ') {
                continue;
            }
            compact[len++] = ' ';
        }
        int start = 0;
        int end = len;
        while (start < end && compact[start] == ' ') {
            start++;
        }
        while (end > start && compact[end - 1] == ' ') {
            end--;
        }
        return new String(compact, start, end - start);
    }

    public static List<String> splitTerms(String query) {
        if (query == null || query.isBlank()) {
            return List.of();
        }
        String[] raw = query.trim().split("\\s+");
        List<String> out = new ArrayList<>(raw.length);
        int budget = MAX_QUERY_RUNES;
        for (String field : raw) {
            if (budget <= 0) {
                break;
            }
            String term = normalize(field);
            if (term.isEmpty()) {
                continue;
            }
            int[] cp = term.codePoints().toArray();
            if (cp.length > budget) {
                term = new String(cp, 0, budget);
                budget = 0;
            } else {
                budget -= cp.length;
            }
            out.add(term);
        }
        return out;
    }

    public static List<String> splitMetaTerms(String rawQuery) {
        if (rawQuery == null || rawQuery.isBlank()) {
            return List.of();
        }
        String[] raw = rawQuery.trim().split("\\s+");
        List<String> out = new ArrayList<>(raw.length);
        int budget = MAX_QUERY_RUNES;
        for (String field : raw) {
            if (budget <= 0) {
                break;
            }
            String candidate = field;
            if (UrlRules.isHttpUrl(field)) {
                List<String> tokens = UrlRules.searchTokens(field);
                if (!tokens.isEmpty()) {
                    candidate = tokens.get(0);
                }
            }
            String term = normalize(candidate);
            if (term.isEmpty()) {
                continue;
            }
            int[] cp = term.codePoints().toArray();
            if (cp.length > budget) {
                term = new String(cp, 0, budget);
                budget = 0;
            } else {
                budget -= cp.length;
            }
            out.add(term);
        }
        return out;
    }

    public static SubtitleDoc buildDoc(long videoId, String track, List<SubtitleSegment> segs) {
        List<SubtitleSegment> ordered = ensureSortedSegments(segs);
        StringBuilder b = new StringBuilder();
        List<Anchor> anchors = new ArrayList<>(ordered.size());
        int pos = 0;
        int last = 0;
        long prevEndMs = 0;
        String prevSpk = "";
        boolean have = false;

        for (int idx = 0; idx < ordered.size(); idx++) {
            SubtitleSegment s = ordered.get(idx);
            String text = normalize(s.text());
            if (text.isEmpty()) {
                continue;
            }
            int first = text.codePointAt(0);
            String spk = s.spk() == null ? "" : s.spk();
            if (have) {
                long dt = s.startMs() - prevEndMs;
                boolean speakerBreak = !prevSpk.isEmpty() && !spk.isEmpty() && !spk.equals(prevSpk);
                if (dt > SILENCE_BREAK_MS) {
                    int pad = Math.min(GAP_MAX + 1, Math.max(1, (int) (dt / 250L)));
                    for (int p = 0; p < pad; p++) {
                        b.append('\0');
                    }
                    pos += pad;
                } else if (speakerBreak) {
                    b.append('\0');
                    pos++;
                } else if (!isCjk(last) && !isCjk(first)) {
                    b.append(' ');
                    pos++;
                }
            }
            int start = pos;
            b.append(text);
            int cpLen = text.codePointCount(0, text.length());
            pos += cpLen;

            anchors.add(new Anchor(start, pos, idx, s.startMs(), s.endMs(), spk));
            last = text.codePointBefore(text.length());
            prevEndMs = Math.max(s.endMs(), s.startMs());
            prevSpk = spk;
            have = true;
        }
        return new SubtitleDoc(videoId, track, "", b.toString(), anchors, ordered);
    }

    private static List<SubtitleSegment> ensureSortedSegments(List<SubtitleSegment> segs) {
        if (segs == null || segs.size() <= 1) {
            return segs == null ? List.of() : segs;
        }
        for (int i = 1; i < segs.size(); i++) {
            if (segs.get(i).startMs() < segs.get(i - 1).startMs()) {
                List<SubtitleSegment> copy = new ArrayList<>(segs);
                copy.sort(Comparator.comparingLong(SubtitleSegment::startMs));
                return copy;
            }
        }
        return segs;
    }

    private static boolean isPunctAt(int[] runes, int i, int r) {
        switch (r) {
            case '。', '，', '、', '；', '：', '！', '？', '…', '—', '「', '」', '『', '』',
                    '（', '）', '《', '》', '【', '】', '〈', '〉', '·', '～' -> {
                return true;
            }
            case ',', '.', ';', ':', '!', '?', '"', '\'', '(', ')', '[', ']', '{', '}' -> {
                return adjacentCjk(runes, i);
            }
            default -> {
                return false;
            }
        }
    }

    private static boolean adjacentCjk(int[] runes, int i) {
        if (i > 0 && isCjk(runes[i - 1])) {
            return true;
        }
        return i + 1 < runes.length && isCjk(runes[i + 1]);
    }

    private static int prevNonSpace(int[] runes, int i) {
        for (int j = i - 1; j >= 0; j--) {
            if (runes[j] != ' ') {
                return j;
            }
        }
        return -1;
    }

    private static int nextNonSpace(int[] runes, int i) {
        for (int j = i + 1; j < runes.length; j++) {
            if (runes[j] != ' ') {
                return j;
            }
        }
        return -1;
    }

    public static boolean isCjk(int cp) {
        return (cp >= 0x4E00 && cp <= 0x9FFF)
                || (cp >= 0x3400 && cp <= 0x4DBF)
                || (cp >= 0xF900 && cp <= 0xFAFF)
                || (cp >= 0x3040 && cp <= 0x30FF)
                || (cp >= 0xAC00 && cp <= 0xD7AF);
    }
}
