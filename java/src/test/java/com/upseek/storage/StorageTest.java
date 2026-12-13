package com.upseek.storage;

import static org.assertj.core.api.Assertions.assertThat;
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.mockito.ArgumentMatchers.anyLong;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.inOrder;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

import com.upseek.core.UpseekProperties;
import com.upseek.dal.repo.ObjGcQueueRepository;
import java.time.Duration;
import java.time.Instant;
import org.junit.jupiter.api.Test;
import org.mockito.InOrder;

class StorageTest {

    @Test
    void presignGetUsesUtcMidnightRelativePathAndNormalizesDefaultPorts() {
        UpseekProperties props = new UpseekProperties();
        props.getS3().setEndpoint("http://127.0.0.1:8333");
        props.getS3().setPublicEndpoint("");
        props.getS3().setBucket("upseek");
        AwsV4Presigner presigner = new AwsV4Presigner(props);

        Instant now = Instant.parse("2026-12-10T15:30:45Z");
        String url = presigner.presignGet("videos/5/sprite_abc.pack", now);

        assertThat(url)
                .startsWith("/upseek/videos/5/sprite_abc.pack?")
                .contains("X-Amz-Date=20261210T000000Z")
                .contains("X-Amz-Expires=172800")
                .contains("X-Amz-Signature=");

        // Explicit default port :443 on https public_endpoint must be stripped
        props.getS3().setPublicEndpoint("https://cdn.example.com:443");
        AwsV4Presigner pub = new AwsV4Presigner(props);
        String absUrl = pub.presignGet("videos/5/cover_abc.webp", now);
        assertThat(absUrl)
                .startsWith("https://cdn.example.com/upseek/videos/5/cover_abc.webp?")
                .doesNotContain(":443")
                .contains("X-Amz-Date=20261210T000000Z");

        // S3StorageService forwards explicit signing timestamp to AwsV4Presigner
        S3StorageService svc = new S3StorageService(null, props, pub);
        assertThat(svc.presignGet("videos/5/cover_abc.webp", now)).isEqualTo(absUrl);
    }

    @Test
    void presignUploadPartSignsContentLengthAndHost() {
        UpseekProperties props = new UpseekProperties();
        props.getS3().setEndpoint("http://127.0.0.1:8333");
        props.getS3().setPublicEndpoint("");
        AwsV4Presigner presigner = new AwsV4Presigner(props);

        Instant now = Instant.parse("2026-12-10T06:00:00Z");
        String url = presigner.presignUploadPart("uploads/test.mp4", "up-123", 1, 8L << 20, now, Duration.ofHours(1));

        assertThat(url)
                .startsWith("/upseek/uploads/test.mp4?")
                .contains("partNumber=1")
                .contains("uploadId=up-123")
                .contains("X-Amz-Expires=3600")
                .contains("content-length")
                .contains("host");
    }

    @Test
    void objGcServiceSortsKeysAndEnforcesDisarmRowsAffected() {
        assertThat(ObjGcService.STAGE_GRACE).isGreaterThan(Duration.ofHours(24));
        ObjGcQueueRepository repo = mock(ObjGcQueueRepository.class);
        ObjGcService gc = new ObjGcService(repo);

        gc.stage(ObjGcService.STAGE_GRACE, "videos/2/b.webp", "videos/1/a.webp", "videos/2/b.webp", "  ");
        InOrder order = inOrder(repo);
        order.verify(repo).stage(eq("videos/1/a.webp"), anyLong());
        order.verify(repo).stage(eq("videos/2/b.webp"), anyLong());

        // retireReplaced is a no-op when empty or unchanged
        gc.retireReplaced(ObjGcService.RETIRE_GRACE, "", "videos/1/a.webp");
        gc.retireReplaced(ObjGcService.RETIRE_GRACE, "videos/1/a.webp", "videos/1/a.webp");
        verify(repo, never()).retire(eq("videos/1/a.webp"), eq(0), anyLong());

        // disarmStaged throws NotStagedException when affected == 0
        when(repo.disarm("uploads/reaped.mp4")).thenReturn(0);
        assertThatThrownBy(() -> gc.disarmStaged("uploads/reaped.mp4"))
                .isInstanceOf(NotStagedException.class);

        when(repo.disarm("uploads/live.mp4")).thenReturn(1);
        gc.disarmStaged("uploads/live.mp4");
    }

    @Test
    void objectKeysLayoutAndSha256HelpersMatchGo() {
        assertThat(ObjectKeys.tmpCancelKey(10, 2)).isEqualTo("tmp/cancel/10/2");
        assertThat(ObjectKeys.tmpAttemptPrefix(10, 2, 1)).isEqualTo("tmp/10/2/1/");
        String hex = ObjectKeys.sha256Hex("hello".getBytes());
        assertThat(ObjectKeys.normalizeSha256Hex(hex.toUpperCase())).isEqualTo(hex);
        assertThat(ObjectKeys.encodeSha256Hex(ObjectKeys.decodeSha256Hex(hex))).isEqualTo(hex);
        assertThat(ObjectKeys.extFromFilename("movie.MKV", "mp4")).isEqualTo("mkv");
    }
}
