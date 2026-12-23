package com.upseek.search;

import com.upseek.search.SearchModels.Anchor;
import com.upseek.search.SearchModels.HitView;
import com.upseek.search.SearchModels.SubtitleDoc;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Comparator;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.function.ToDoubleFunction;

/**
 * Exact Java port of Go's {@code internal/search/score.go}, {@code all.go} scoring
 * functions, and {@code snippetWindow}: single-pass bigram hash MCS extraction,
 * exact O(k log k) weighted interval scheduling DP, DisjunctionMax fusion,
 * and CJK-aware snippet highlighting.
 */
public final class SubtitleReranker {

    public static final int GAP_MAX = 20;
    public static final double DECAY_SCALE = 8.0;
    public static final double FIELD_DECAY_SCALE = 64.0;
    public static final double SPLIT_ALPHA = 0.8;
    public static final double MIN_SCORE = 0.05;
    public static final int SNIPPET_RUNES = 80;

    public static final double WEIGHT_ID = 1.50;
    public static final double WEIGHT_CREATOR = 1.40;
    public static final double WEIGHT_TITLE = 1.15;
    public static final double WEIGHT_SUBTITLE = 1.00;
    public static final double WEIGHT_TAGS = 0.85;
    public static final double SYNERGY_TIE_BREAKER = 0.20;
    public static final double MAX_DENSITY_BONUS = 0.06;
    public static final double DENSITY_SCALE = 0.02;

    @FunctionalInterface
    public interface IdfFunc {
        double idf(String gram, int n);
    }

    public static final IdfFunc UNIT_IDF = (gram, n) -> 1.0;

    public record Fragment(int term, int termFrom, int pos, int len, double weight, boolean split) {
        double effectiveWeight() {
            return split ? weight * SPLIT_ALPHA : weight;
        }
    }

    public record ScoredHit(int start, int end, double score) {}

    public record CreatorScore(double raw, double score) {}

    private SubtitleReranker() {}

    public static double termWeight(String term, IdfFunc idf) {
        int cpCount = term.codePointCount(0, term.length());
        return cpCount * fragmentIdf(term, idf);
    }

    public static double fragmentIdf(String s, IdfFunc idf) {
        int[] r = s.codePoints().toArray();
        double best = 0.0;
        for (int n = 1; n <= 3; n++) {
            for (int i = 0; i + n <= r.length; i++) {
                double v = idf.idf(new String(r, i, n), n);
                if (v > best) {
                    best = v;
                }
            }
        }
        return best;
    }

    public static List<Fragment> findFragments(List<String> terms, String doc, IdfFunc idf) {
        if (doc == null || doc.isEmpty() || terms == null || terms.isEmpty()) {
            return List.of();
        }
        int[] docRunes = doc.codePoints().toArray();
        int nDoc = docRunes.length;
        if (nDoc == 0) {
            return List.of();
        }

        int nTerms = terms.size();
        int[][] termRunes = new int[nTerms][];
        double[] fullWeights = new double[nTerms];
        int numBigrams = 0;
        boolean hasSingle = false;

        for (int ti = 0; ti < nTerms; ti++) {
            String term = terms.get(ti);
            int[] tr = term.codePoints().toArray();
            termRunes[ti] = tr;
            if (tr.length == 1) {
                hasSingle = true;
                fullWeights[ti] = fragmentIdf(term, idf);
            } else if (tr.length >= 2) {
                numBigrams += tr.length - 1;
                fullWeights[ti] = tr.length * fragmentIdf(term, idf);
            }
        }

        List<Fragment> out = new ArrayList<>(16);

        if (hasSingle) {
            for (int ti = 0; ti < nTerms; ti++) {
                int[] tr = termRunes[ti];
                if (tr.length != 1) {
                    continue;
                }
                int r0 = tr[0];
                double w = fullWeights[ti];
                for (int j = 0; j < nDoc; j++) {
                    if (docRunes[j] == r0) {
                        out.add(new Fragment(ti, 0, j, 1, w, false));
                    }
                }
            }
        }

        if (numBigrams == 0 || nDoc < 2) {
            return out;
        }

        int capSlots = 128;
        while (capSlots < numBigrams * 2) {
            capSlots <<= 1;
        }
        long[] slotKeys = new long[capSlots];
        int[] slotHeads = new int[capSlots];
        boolean[] slotUsed = new boolean[capSlots];
        Arrays.fill(slotHeads, -1);

        int[] occTi = new int[numBigrams];
        int[] occFrom = new int[numBigrams];
        int[] occNext = new int[numBigrams];
        int slotMask = capSlots - 1;

        long firstMask = 0L;
        int occCursor = 0;
        for (int ti = nTerms - 1; ti >= 0; ti--) {
            int[] tr = termRunes[ti];
            if (tr.length < 2) {
                continue;
            }
            for (int i = tr.length - 2; i >= 0; i--) {
                int r0 = tr[i];
                int r1 = tr[i + 1];
                firstMask |= 1L << ((r0 * 0x9E3779B1) >>> 26);
                long key = ((r0 & 0xFFFFFFFFL) << 32) | (r1 & 0xFFFFFFFFL);
                int pos = (int) (((key * 0x9E3779B97F4A7C15L) >>> 50) & slotMask);
                while (slotUsed[pos] && slotKeys[pos] != key) {
                    pos = (pos + 1) & slotMask;
                }
                if (!slotUsed[pos]) {
                    slotUsed[pos] = true;
                    slotKeys[pos] = key;
                    slotHeads[pos] = -1;
                }
                occTi[occCursor] = ti;
                occFrom[occCursor] = i;
                occNext[occCursor] = slotHeads[pos];
                slotHeads[pos] = occCursor;
                occCursor++;
            }
        }

        for (int j = 0; j + 1 < nDoc; j++) {
            int r0 = docRunes[j];
            if ((firstMask & (1L << ((r0 * 0x9E3779B1) >>> 26))) == 0L) {
                continue;
            }
            long key = ((r0 & 0xFFFFFFFFL) << 32) | (docRunes[j + 1] & 0xFFFFFFFFL);
            int pos = (int) (((key * 0x9E3779B97F4A7C15L) >>> 50) & slotMask);
            boolean found = false;
            while (slotUsed[pos]) {
                if (slotKeys[pos] == key) {
                    found = true;
                    break;
                }
                pos = (pos + 1) & slotMask;
            }
            if (!found) {
                continue;
            }

            for (int idx = slotHeads[pos]; idx >= 0; idx = occNext[idx]) {
                int ti = occTi[idx];
                int i = occFrom[idx];
                int[] tr = termRunes[ti];
                if (i > 0 && j > 0 && tr[i - 1] == docRunes[j - 1]) {
                    continue;
                }
                int l = 2;
                int maxL = Math.min(tr.length - i, nDoc - j);
                while (l < maxL && tr[i + l] == docRunes[j + l]) {
                    l++;
                }
                boolean split = i != 0 || l != tr.length;
                double weight = split
                        ? l * fragmentIdf(new String(tr, i, l), idf)
                        : fullWeights[ti];
                out.add(new Fragment(ti, i, j, l, weight, split));
            }
        }
        return out;
    }

    public static List<ScoredHit> scoreWindows(List<Fragment> inputFrags, List<String> terms, IdfFunc idf) {
        if (inputFrags == null || inputFrags.isEmpty()) {
            return List.of();
        }
        List<Fragment> frags = new ArrayList<>(inputFrags);
        frags.sort(Comparator.comparingInt(Fragment::pos)
                .thenComparingInt(Fragment::term)
                .thenComparingInt(Fragment::termFrom));

        double denom = 0.0;
        for (String t : terms) {
            denom += termWeight(t, idf);
        }
        if (denom <= 0.0) {
            return List.of();
        }

        List<ScoredHit> hits = new ArrayList<>();
        List<Fragment> cur = new ArrayList<>();
        cur.add(frags.get(0));
        int windowMaxEnd = frags.get(0).pos() + frags.get(0).len();

        for (int i = 1; i < frags.size(); i++) {
            Fragment f = frags.get(i);
            if (f.pos() - windowMaxEnd <= GAP_MAX) {
                cur.add(f);
                windowMaxEnd = Math.max(windowMaxEnd, f.pos() + f.len());
            } else {
                ScoredHit h = scoreWindow(cur, denom);
                if (h.score() >= MIN_SCORE) {
                    hits.add(h);
                }
                cur = new ArrayList<>();
                cur.add(f);
                windowMaxEnd = f.pos() + f.len();
            }
        }
        ScoredHit last = scoreWindow(cur, denom);
        if (last.score() >= MIN_SCORE) {
            hits.add(last);
        }
        return hits;
    }

    private static ScoredHit scoreWindow(List<Fragment> win, double denom) {
        double maxEff = 0.0;
        for (Fragment f : win) {
            maxEff = Math.max(maxEff, f.effectiveWeight());
        }
        boolean tryAll = win.size() <= 64;
        double bestNum = -1.0;
        for (int i = 0; i < win.size(); i++) {
            if (!tryAll && win.get(i).effectiveWeight() < maxEff) {
                continue;
            }
            bestNum = Math.max(bestNum, windowScore(win, i));
        }
        double score = Math.min(1.0, bestNum / denom);
        int start = win.get(0).pos();
        int end = win.get(0).pos() + win.get(0).len();
        for (Fragment f : win) {
            start = Math.min(start, f.pos());
            end = Math.max(end, f.pos() + f.len());
        }
        return new ScoredHit(start, end, score);
    }

    private static double windowScore(List<Fragment> win, int best) {
        Fragment anchor = win.get(best);
        return anchor.effectiveWeight() + selectComplement(win, best, f -> fragmentScore(f, anchor));
    }

    private static double fragmentScore(Fragment f, Fragment best) {
        double d = gapDistance(f, best);
        return f.effectiveWeight() / (1.0 + d / DECAY_SCALE);
    }

    private static int gapDistance(Fragment a, Fragment b) {
        int aEnd = a.pos() + a.len();
        int bEnd = b.pos() + b.len();
        if (aEnd <= b.pos()) {
            return b.pos() - aEnd;
        }
        if (bEnd <= a.pos()) {
            return a.pos() - bEnd;
        }
        return 0;
    }

    public static double scoreField(List<String> terms, String normText, IdfFunc idf) {
        if (terms == null || terms.isEmpty() || normText == null || normText.isEmpty()) {
            return 0.0;
        }
        double denom = 0.0;
        for (String t : terms) {
            denom += termWeight(t, idf);
        }
        if (denom <= 0.0) {
            return 0.0;
        }
        List<Fragment> frags = findFragments(terms, normText, idf);
        if (frags.isEmpty()) {
            return 0.0;
        }

        if (normText.indexOf('\0') >= 0) {
            Map<Integer, List<Integer>> byTerm = new HashMap<>();
            for (int i = 0; i < frags.size(); i++) {
                byTerm.computeIfAbsent(frags.get(i).term(), k -> new ArrayList<>()).add(i);
            }
            double num = 0.0;
            for (List<Integer> idxs : byTerm.values()) {
                num += maxTermIntervalSum(frags, idxs, Fragment::effectiveWeight);
            }
            double score = Math.min(1.0, num / denom);
            return score < MIN_SCORE ? 0.0 : score;
        }

        double maxEff = 0.0;
        for (Fragment f : frags) {
            maxEff = Math.max(maxEff, f.effectiveWeight());
        }
        boolean tryAll = frags.size() <= 64;
        double bestNum = 0.0;
        for (int i = 0; i < frags.size(); i++) {
            Fragment anchor = frags.get(i);
            if (!tryAll && anchor.effectiveWeight() < maxEff) {
                continue;
            }
            double num = anchor.effectiveWeight()
                    + selectComplement(
                            frags, i, f -> f.effectiveWeight() / (1.0 + gapDistance(f, anchor) / FIELD_DECAY_SCALE));
            bestNum = Math.max(bestNum, num);
        }
        double score = Math.min(1.0, bestNum / denom);
        return score < MIN_SCORE ? 0.0 : score;
    }

    private static double selectComplement(List<Fragment> frags, int best, ToDoubleFunction<Fragment> weightOf) {
        Fragment anchor = frags.get(best);
        Map<Integer, List<Integer>> byTerm = new HashMap<>();
        for (int i = 0; i < frags.size(); i++) {
            if (i != best) {
                byTerm.computeIfAbsent(frags.get(i).term(), k -> new ArrayList<>()).add(i);
            }
        }
        double sum = 0.0;
        for (Map.Entry<Integer, List<Integer>> e : byTerm.entrySet()) {
            if (e.getKey() != anchor.term()) {
                sum += maxTermIntervalSum(frags, e.getValue(), weightOf);
                continue;
            }
            List<Integer> left = new ArrayList<>();
            List<Integer> right = new ArrayList<>();
            for (int idx : e.getValue()) {
                Fragment f = frags.get(idx);
                if (f.termFrom() + f.len() <= anchor.termFrom()) {
                    left.add(idx);
                } else if (f.termFrom() >= anchor.termFrom() + anchor.len()) {
                    right.add(idx);
                }
            }
            sum += maxTermIntervalSum(frags, left, weightOf);
            sum += maxTermIntervalSum(frags, right, weightOf);
        }
        return sum;
    }

    private static double maxTermIntervalSum(
            List<Fragment> frags, List<Integer> idxs, ToDoubleFunction<Fragment> weightOf) {
        if (idxs.isEmpty()) {
            return 0.0;
        }
        List<Integer> sorted = new ArrayList<>(idxs);
        sorted.sort((a, b) -> {
            Fragment fa = frags.get(a);
            Fragment fb = frags.get(b);
            int cmp = Integer.compare(fa.termFrom() + fa.len(), fb.termFrom() + fb.len());
            if (cmp != 0) {
                return cmp;
            }
            return Integer.compare(fa.termFrom(), fb.termFrom());
        });

        int n = sorted.size();
        int[] ends = new int[n];
        for (int i = 0; i < n; i++) {
            Fragment f = frags.get(sorted.get(i));
            ends[i] = f.termFrom() + f.len();
        }
        double[] dp = new double[n + 1];
        for (int i = 1; i <= n; i++) {
            Fragment f = frags.get(sorted.get(i - 1));
            int prev = upperBound(ends, f.termFrom());
            double cand = dp[prev] + weightOf.applyAsDouble(f);
            dp[i] = Math.max(cand, dp[i - 1]);
        }
        return dp[n];
    }

    /** First index j in [0, n] with ends[j] > target. */
    private static int upperBound(int[] ends, int target) {
        int lo = 0;
        int hi = ends.length;
        while (lo < hi) {
            int mid = (lo + hi) >>> 1;
            if (ends[mid] > target) {
                hi = mid;
            } else {
                lo = mid + 1;
            }
        }
        return lo;
    }

    public static CreatorScore scoreCreatorMatch(List<String> terms, String name, String uid, IdfFunc idf) {
        double sName = entityMatchQuality(terms, SubtitleNorm.normalize(name), idf);
        double sUid = entityMatchQuality(terms, SubtitleNorm.normalize(uid), idf);
        double raw = Math.max(sName, sUid);
        return new CreatorScore(raw, WEIGHT_CREATOR * raw);
    }

    private static double entityMatchQuality(List<String> terms, String normTarget, IdfFunc idf) {
        double rq = scoreField(terms, normTarget, idf);
        if (rq <= 0.0 || normTarget.isEmpty()) {
            return 0.0;
        }
        int[] targetRunes = normTarget.codePoints().toArray();
        List<Fragment> frags = findFragments(terms, normTarget, idf);
        if (frags.isEmpty()) {
            return 0.0;
        }
        int targetLen = 0;
        for (int r : targetRunes) {
            if (r != ' ') {
                targetLen++;
            }
        }
        if (targetLen == 0) {
            return 0.0;
        }
        boolean[] docCovered = new boolean[targetRunes.length];
        Set<Long> qCovered = new HashSet<>();
        for (Fragment f : frags) {
            for (int k = 0; k < f.len(); k++) {
                int p = f.pos() + k;
                if (p < docCovered.length && targetRunes[p] != ' ') {
                    docCovered[p] = true;
                    qCovered.add(((long) f.term() << 32) | ((f.termFrom() + k) & 0xFFFFFFFFL));
                }
            }
        }
        int docCnt = 0;
        for (boolean v : docCovered) {
            if (v) {
                docCnt++;
            }
        }
        int matched = Math.min(docCnt, qCovered.size());
        double pe = Math.min(1.0, (double) matched / targetLen);
        if (rq + pe <= 0.0) {
            return 0.0;
        }
        return 2.0 * rq * pe / (rq + pe);
    }

    public static double fuseVideoScore(
            boolean exactId, double sTitle, double sTags, double sSub, int subHitCount) {
        double cId = exactId ? WEIGHT_ID : 0.0;
        double cTitle = WEIGHT_TITLE * sTitle;
        double cSub = 0.0;
        if (sSub > 0.0) {
            double bonus = subHitCount > 1
                    ? Math.min(MAX_DENSITY_BONUS, DENSITY_SCALE * Math.log(subHitCount))
                    : 0.0;
            cSub = WEIGHT_SUBTITLE * (sSub + bonus);
        }
        double cTags = WEIGHT_TAGS * sTags;

        double[] channels = {cId, cTitle, cSub, cTags};
        int bestIdx = 0;
        double bestVal = channels[0];
        for (int i = 1; i < channels.length; i++) {
            if (channels[i] > bestVal) {
                bestVal = channels[i];
                bestIdx = i;
            }
        }
        if (bestVal <= 0.0) {
            return 0.0;
        }
        double other = 0.0;
        for (int i = 0; i < channels.length; i++) {
            if (i != bestIdx) {
                other += channels[i];
            }
        }
        return bestVal + SYNERGY_TIE_BREAKER * other;
    }

    public static HitView toView(SubtitleDoc doc, ScoredHit hit) {
        Anchor start = anchorAt(doc.anchors(), hit.start());
        Anchor end = anchorAt(doc.anchors(), hit.end() - 1);
        if (start == null || end == null) {
            return null;
        }
        SnippetResult sr = snippetWindow(doc, start.segIdx(), end.segIdx());
        return new HitView(
                doc.track(),
                start.startMs() / 1000.0,
                end.endMs() / 1000.0,
                hit.score(),
                sr.text(),
                sr.hlStart(),
                sr.hlEnd(),
                start.spk(),
                null);
    }

    public record SnippetResult(String text, int hlStart, int hlEnd) {}

    public static SnippetResult snippetWindow(SubtitleDoc doc, int fromSeg, int toSeg) {
        if (doc.segments() == null || fromSeg < 0 || fromSeg >= doc.segments().size()) {
            return new SnippetResult("", 0, 0);
        }
        int clampedTo = Math.min(toSeg, doc.segments().size() - 1);

        String before = "";
        boolean beforeTruncated = false;
        for (int i = fromSeg - 1; i >= 0; i--) {
            String seg = doc.segments().get(i).text();
            String trimmed = seg == null ? "" : seg.strip();
            if (trimmed.isEmpty()) {
                continue;
            }
            String candidate = joinCueText(trimmed, before);
            int[] cp = candidate.codePoints().toArray();
            if (cp.length <= SNIPPET_RUNES) {
                before = candidate;
                continue;
            }
            beforeTruncated = true;
            if (before.isEmpty()) {
                before = new String(cp, cp.length - SNIPPET_RUNES, SNIPPET_RUNES).strip();
            }
            break;
        }
        if (beforeTruncated && !before.isEmpty() && !before.startsWith("…")) {
            before = "…" + before;
        }

        String hit = "";
        for (int i = fromSeg; i <= clampedTo; i++) {
            hit = joinCueText(hit, doc.segments().get(i).text());
        }

        String after = "";
        boolean afterTruncated = false;
        for (int i = clampedTo + 1; i < doc.segments().size(); i++) {
            String seg = doc.segments().get(i).text();
            String trimmed = seg == null ? "" : seg.strip();
            if (trimmed.isEmpty()) {
                continue;
            }
            String candidate = joinCueText(after, trimmed);
            int[] cp = candidate.codePoints().toArray();
            if (cp.length <= SNIPPET_RUNES) {
                after = candidate;
                continue;
            }
            afterTruncated = true;
            if (after.isEmpty()) {
                after = new String(cp, 0, SNIPPET_RUNES).strip();
            }
            break;
        }
        if (afterTruncated && !after.isEmpty() && !after.endsWith("…")) {
            after = after + "…";
        }

        String prefix = before;
        if (needCueSpace(prefix, hit)) {
            prefix = prefix + " ";
        }
        int hlStart = prefix.codePointCount(0, prefix.length());
        String out = prefix + hit;
        int hlEnd = hlStart + hit.codePointCount(0, hit.length());
        if (!after.isEmpty()) {
            out = out.isEmpty() ? after : (needCueSpace(out, after) ? out + " " + after : out + after);
        }
        return new SnippetResult(out, hlStart, hlEnd);
    }

    private static boolean isFullwidthPunct(int cp) {
        return switch (cp) {
            case '，', '。', '！', '？', '；', '：', '、', '…', '—',
                    '「', '」', '『', '』', '“', '”', '‘', '’',
                    '（', '）', '《', '》', '【', '】', '〈', '〉' -> true;
            default -> false;
        };
    }

    private static boolean needCueSpace(String left, String right) {
        if (left.isEmpty() || right.isEmpty()) {
            return false;
        }
        int last = left.codePointBefore(left.length());
        int first = right.codePointAt(0);
        return !isFullwidthPunct(last) && !isFullwidthPunct(first);
    }

    private static String joinCueText(String left, String right) {
        String l = left == null ? "" : left.strip();
        String r = right == null ? "" : right.strip();
        if (l.isEmpty()) {
            return r;
        }
        if (r.isEmpty()) {
            return l;
        }
        return needCueSpace(l, r) ? l + " " + r : l + r;
    }

    private static Anchor anchorAt(List<Anchor> anchors, int pos) {
        if (anchors == null || anchors.isEmpty()) {
            return null;
        }
        int lo = 0;
        int hi = anchors.size();
        while (lo < hi) {
            int mid = (lo + hi) >>> 1;
            if (anchors.get(mid).seqEnd() > pos) {
                hi = mid;
            } else {
                lo = mid + 1;
            }
        }
        if (lo < anchors.size() && anchors.get(lo).seqStart() <= pos) {
            return anchors.get(lo);
        }
        return null;
    }
}
