package com.upseek.storage;

import com.upseek.core.UpseekProperties;
import java.net.URI;
import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.time.ZoneOffset;
import java.time.temporal.ChronoUnit;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import org.springframework.stereotype.Component;
import software.amazon.awssdk.http.SdkHttpMethod;
import software.amazon.awssdk.http.SdkHttpRequest;
import software.amazon.awssdk.http.auth.aws.signer.AwsV4FamilyHttpSigner;
import software.amazon.awssdk.http.auth.aws.signer.AwsV4HttpSigner;
import software.amazon.awssdk.http.auth.spi.signer.SignRequest;
import software.amazon.awssdk.http.auth.spi.signer.SignedRequest;
import software.amazon.awssdk.identity.spi.AwsCredentialsIdentity;

/**
 * Offline SigV4 presigner backed by AWS SDK v2 {@link AwsV4HttpSigner}:
 * - GET URLs pin signing clock to UTC 00:00:00Z with 48h (172800s) TTL for browser cache reuse.
 * - UploadPart PUT URLs sign exact {@code Content-Length} into {@code X-Amz-SignedHeaders}.
 * - Default ports (:80 on http, :443 on https) are normalized away before signing so Host matches browser wire headers.
 * - Emits same-origin relative path {@code /<bucket>/<key>?...} when {@code s3.public_endpoint} is empty.
 */
@Component
public class AwsV4Presigner {

    public static final Duration PRESIGN_GET_TTL = Duration.ofHours(48);
    public static final Duration PRESIGN_UPLOAD_PART_TTL = Duration.ofHours(1);

    private final AwsV4HttpSigner signer = AwsV4HttpSigner.create();
    private final UpseekProperties.S3 s3Props;
    private final AwsCredentialsIdentity credentials;

    public AwsV4Presigner(UpseekProperties props) {
        this.s3Props = props.getS3();
        this.credentials = AwsCredentialsIdentity.create(s3Props.getAccessKey(), s3Props.getSecretKey());
    }

    public String presignGet(String key) {
        return presignGet(key, Instant.now());
    }

    public String presignGet(String key, Instant now) {
        if (key == null || key.isBlank()) {
            return "";
        }
        Instant dayStart = now.truncatedTo(ChronoUnit.DAYS);
        return presign(SdkHttpMethod.GET, key, Map.of(), 0L, dayStart, PRESIGN_GET_TTL);
    }

    public String presignUploadPart(
            String key, String uploadId, int partNumber, long contentLength, Instant now, Duration expires) {
        if (key == null || key.isBlank() || uploadId == null || uploadId.isBlank() || partNumber < 1) {
            return "";
        }
        Duration ttl = (expires == null || expires.isNegative() || expires.isZero())
                ? PRESIGN_UPLOAD_PART_TTL
                : expires;
        Map<String, String> query = new LinkedHashMap<>();
        query.put("partNumber", Integer.toString(partNumber));
        query.put("uploadId", uploadId);
        return presign(SdkHttpMethod.PUT, key, query, contentLength, now, ttl);
    }

    private String presign(
            SdkHttpMethod method,
            String key,
            Map<String, String> extraQuery,
            long contentLength,
            Instant signingTime,
            Duration expires) {
        String publicEndpoint = s3Props.getPublicEndpoint();
        boolean relative = (publicEndpoint == null || publicEndpoint.isBlank());
        String baseRaw = relative ? s3Props.getEndpoint() : publicEndpoint;
        if (baseRaw == null || baseRaw.isBlank() || s3Props.getBucket() == null || s3Props.getBucket().isBlank()) {
            return "";
        }

        URI baseUri = URI.create(baseRaw.trim());
        String scheme = baseUri.getScheme().toLowerCase();
        String host = baseUri.getHost();
        int port = normalizePort(scheme, baseUri.getPort());

        String trimmedPrefix = baseUri.getRawPath() == null ? "" : baseUri.getRawPath().replaceAll("/+$", "");
        String cleanKey = key.replaceFirst("^/+", "");
        String encodedPath = trimmedPrefix + "/" + encodePathSegment(s3Props.getBucket()) + "/" + encodeS3Key(cleanKey);

        SdkHttpRequest.Builder reqBuilder = SdkHttpRequest.builder()
                .protocol(scheme)
                .host(host)
                .method(method)
                .encodedPath(encodedPath);
        if (port > 0) {
            reqBuilder.port(port);
        }
        for (Map.Entry<String, String> e : extraQuery.entrySet()) {
            reqBuilder.putRawQueryParameter(e.getKey(), e.getValue());
        }
        if (contentLength > 0) {
            reqBuilder.putHeader("Content-Length", Long.toString(contentLength));
        }

        Duration safeTtl = expires.getSeconds() < 1 ? Duration.ofSeconds(1) : expires;
        SignedRequest signed = signer.sign(SignRequest.builder(credentials)
                .request(reqBuilder.build())
                .putProperty(AwsV4HttpSigner.SERVICE_SIGNING_NAME, "s3")
                .putProperty(AwsV4HttpSigner.REGION_NAME, s3Props.getRegion())
                .putProperty(AwsV4FamilyHttpSigner.AUTH_LOCATION, AwsV4FamilyHttpSigner.AuthLocation.QUERY_STRING)
                .putProperty(AwsV4FamilyHttpSigner.EXPIRATION_DURATION, safeTtl)
                .putProperty(AwsV4FamilyHttpSigner.SIGNING_CLOCK, Clock.fixed(signingTime, ZoneOffset.UTC))
                .putProperty(AwsV4FamilyHttpSigner.PAYLOAD_SIGNING_ENABLED, false)
                .putProperty(AwsV4FamilyHttpSigner.DOUBLE_URL_ENCODE, false)
                .putProperty(AwsV4FamilyHttpSigner.NORMALIZE_PATH, false)
                .build());

        URI signedUri = signed.request().getUri();
        if (relative) {
            String rawQuery = signedUri.getRawQuery();
            return signedUri.getRawPath() + (rawQuery != null && !rawQuery.isEmpty() ? "?" + rawQuery : "");
        }
        return signedUri.toString();
    }

    static int normalizePort(String scheme, int port) {
        if (port <= 0) {
            return -1;
        }
        if (("http".equalsIgnoreCase(scheme) && port == 80)
                || ("https".equalsIgnoreCase(scheme) && port == 443)) {
            return -1;
        }
        return port;
    }

    private static String encodeS3Key(String key) {
        String[] segs = key.split("/", -1);
        StringBuilder sb = new StringBuilder(key.length() + 8);
        for (int i = 0; i < segs.length; i++) {
            if (i > 0) {
                sb.append('/');
            }
            sb.append(encodePathSegment(segs[i]));
        }
        return sb.toString();
    }

    private static String encodePathSegment(String seg) {
        return URLEncoder.encode(seg, StandardCharsets.UTF_8)
                .replace("+", "%20")
                .replace("*", "%2A")
                .replace("%7E", "~");
    }
}
