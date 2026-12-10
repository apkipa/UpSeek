package com.upseek.search;

import com.fasterxml.jackson.annotation.JsonInclude;
import java.util.List;

/**
 * Shared DTOs and value records for subtitle, heterogeneous, and visual search,
 * byte-for-byte wire-compatible with Go's {@code internal/search}.
 */
public final class SearchModels {

    private SearchModels() {}

    public static final int VIDEOS_PER_PAGE = 20;
    public static final int MAX_PAGES = 50;
    public static final int MAX_VIDEOS = 1000;
    public static final String KIND_CREATOR = "creator";
    public static final String KIND_VIDEO = "video";

    public record SubtitleSegment(
            long startMs,
            long endMs,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String spk,
            String text) {}

    public record Anchor(int seqStart, int seqEnd, int segIdx, long startMs, long endMs, String spk) {}

    public record SubtitleDoc(
            long videoItemId,
            String track,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String key,
            String normSeq,
            List<Anchor> anchors,
            List<SubtitleSegment> segments) {}

    public record Filters(
            Long creatorId,
            String platform,
            Long videoItemId,
            String track,
            Long fromUnix,
            Long toUnix) {

        public static Filters empty() {
            return new Filters(null, "", null, "", null, null);
        }

        public Filters withoutTrack() {
            return new Filters(creatorId, platform, videoItemId, "", fromUnix, toUnix);
        }

        public String safePlatform() {
            return platform == null ? "" : platform.trim();
        }

        public String safeTrack() {
            return track == null ? "" : track.trim();
        }
    }

    public record SubtitleRequest(String query, Filters filters, int page) {
        public Filters safeFilters() {
            return filters == null ? Filters.empty() : filters;
        }
    }

    public record AllRequest(String query, Filters filters, int page) {
        public Filters safeFilters() {
            return filters == null ? Filters.empty() : filters;
        }
    }

    public record VisualRequest(String text, String image, Filters filters, int page) {
        public Filters safeFilters() {
            return filters == null ? Filters.empty() : filters;
        }
    }

    public record HitView(
            String track,
            double startSec,
            double endSec,
            double score,
            String snippet,
            int hlStart,
            int hlEnd,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String spk,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String jumpUrl) {

        public HitView withTrack(String newTrack) {
            return new HitView(newTrack, startSec, endSec, score, snippet, hlStart, hlEnd, spk, jumpUrl);
        }

        public HitView withJumpUrl(String newJumpUrl) {
            return new HitView(track, startSec, endSec, score, snippet, hlStart, hlEnd, spk, newJumpUrl);
        }
    }

    public record VideoResult(
            long videoItemId,
            long creatorId,
            String title,
            String partTitle,
            String ingestMode,
            String creatorName,
            String platform,
            String coverUrl,
            int durationSec,
            @JsonInclude(JsonInclude.Include.NON_NULL) String pubTime,
            String sourceUrl,
            String mediaStatus,
            double score,
            List<HitView> hits) {}

    public record SubtitleResult(List<VideoResult> items, int total, int page, int size) {}

    public record AllCounts(int videos, int subtitles, int creators) {}

    public record CreatorItem(
            long id,
            String platform,
            String platformUid,
            String name,
            String avatarUrl,
            String spaceUrl,
            int videoCount) {

        public CreatorItem withVideoCount(int count) {
            return new CreatorItem(id, platform, platformUid, name, avatarUrl, spaceUrl, count);
        }
    }

    public record AllVideoItem(
            long videoItemId,
            long creatorId,
            String creatorName,
            String platform,
            String ingestMode,
            String title,
            String partTitle,
            String coverUrl,
            int durationSec,
            @JsonInclude(JsonInclude.Include.NON_NULL) String pubTime,
            String sourceUrl,
            String mediaStatus,
            String ccStatus,
            String asrStatus,
            String visualStatus,
            String visualState,
            String summaryStatus,
            int normVersion,
            String taskStatus,
            boolean matchedMeta,
            int hitCount,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) List<HitView> hits) {}

    public record AllItem(
            String kind,
            double score,
            @JsonInclude(JsonInclude.Include.NON_NULL) CreatorItem creator,
            @JsonInclude(JsonInclude.Include.NON_NULL) AllVideoItem video) {}

    public record AllResult(List<AllItem> items, int total, AllCounts counts, int page, int size) {}

    public record Interval(double startSec, double endSec) {}

    public record VisualFramePayload(
            long videoItemId,
            long creatorId,
            String platform,
            long pubTs,
            int frameCount,
            double repSec,
            List<Interval> intervals) {}

    public record VisualHit(
            double repSec,
            List<Interval> intervals,
            double score,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String jumpUrl) {

        public VisualHit withJumpUrl(String newJumpUrl) {
            return new VisualHit(repSec, intervals, score, newJumpUrl);
        }
    }

    public record VisualVideo(
            long videoItemId,
            long creatorId,
            String title,
            String partTitle,
            String ingestMode,
            String creatorName,
            String platform,
            String coverUrl,
            @JsonInclude(JsonInclude.Include.NON_EMPTY) String spriteUrl,
            int durationSec,
            @JsonInclude(JsonInclude.Include.NON_NULL) String pubTime,
            String sourceUrl,
            String mediaStatus,
            double score,
            List<VisualHit> hits) {}

    public record VisualResult(List<VisualVideo> items, int total, int page, int size) {}

    public record MetaCandidate(long id, String title, String partTitle, List<String> tags, String sourceUrl) {}

    public record VideoMetaIndexInfo(long creatorId, String platform, long pubTs) {}

    public static int[] pageBounds(int total, int page) {
        if (page < 1 || page > MAX_PAGES) {
            return new int[] {0, 0};
        }
        int start = (page - 1) * VIDEOS_PER_PAGE;
        if (start >= total) {
            return new int[] {0, 0};
        }
        int end = Math.min(start + VIDEOS_PER_PAGE, total);
        return new int[] {start, end};
    }
}
