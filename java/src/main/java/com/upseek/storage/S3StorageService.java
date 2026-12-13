package com.upseek.storage;

import com.upseek.core.UpseekProperties;
import java.io.IOException;
import java.io.InputStream;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.HexFormat;
import java.util.List;
import java.util.Objects;
import org.springframework.stereotype.Service;
import software.amazon.awssdk.core.ResponseInputStream;
import software.amazon.awssdk.core.sync.RequestBody;
import software.amazon.awssdk.services.s3.S3Client;
import software.amazon.awssdk.services.s3.model.AbortMultipartUploadRequest;
import software.amazon.awssdk.services.s3.model.CompleteMultipartUploadRequest;
import software.amazon.awssdk.services.s3.model.CompletedMultipartUpload;
import software.amazon.awssdk.services.s3.model.CompletedPart;
import software.amazon.awssdk.services.s3.model.CreateMultipartUploadRequest;
import software.amazon.awssdk.services.s3.model.DeleteObjectRequest;
import software.amazon.awssdk.services.s3.model.GetObjectRequest;
import software.amazon.awssdk.services.s3.model.GetObjectResponse;
import software.amazon.awssdk.services.s3.model.HeadObjectRequest;
import software.amazon.awssdk.services.s3.model.HeadObjectResponse;
import software.amazon.awssdk.services.s3.model.ListMultipartUploadsRequest;
import software.amazon.awssdk.services.s3.model.ListMultipartUploadsResponse;
import software.amazon.awssdk.services.s3.model.ListObjectsV2Request;
import software.amazon.awssdk.services.s3.model.ListObjectsV2Response;
import software.amazon.awssdk.services.s3.model.ListPartsRequest;
import software.amazon.awssdk.services.s3.model.ListPartsResponse;
import software.amazon.awssdk.services.s3.model.MultipartUpload;
import software.amazon.awssdk.services.s3.model.NoSuchKeyException;
import software.amazon.awssdk.services.s3.model.Part;
import software.amazon.awssdk.services.s3.model.PutObjectRequest;
import software.amazon.awssdk.services.s3.model.S3Exception;
import software.amazon.awssdk.services.s3.model.S3Object;

/**
 * Low-level S3/SeaweedFS gateway encapsulating all object I/O and multipart
 * lifecycle operations. Physical deletion methods are package-private so only
 * {@link ObjGcSweeper} (and staging tmp cleanup) inside {@code com.upseek.storage}
 * can invoke {@code deleteObject}.
 */
@Service
public class S3StorageService {

    public static final int MAX_GET_BYTES = 64 * 1024 * 1024;
    private static final HexFormat HEX = HexFormat.of();

    private final S3Client s3;
    private final String bucket;
    private final AwsV4Presigner presigner;

    public S3StorageService(S3Client s3, UpseekProperties props, AwsV4Presigner presigner) {
        this.s3 = s3;
        this.bucket = props.getS3().getBucket();
        this.presigner = presigner;
    }

    public String bucket() {
        return bucket;
    }

    public String presignGet(String key) {
        return presigner.presignGet(key);
    }

    public String presignGet(String key, java.time.Instant now) {
        return now == null ? presigner.presignGet(key) : presigner.presignGet(key, now);
    }

    public String presignUploadPart(
            String key, String uploadId, int partNumber, long contentLength, java.time.Instant now, java.time.Duration expires) {
        return presigner.presignUploadPart(key, uploadId, partNumber, contentLength, now, expires);
    }

    public void putBytes(String key, byte[] data, String contentType) {
        putBytes(key, data, contentType, null);
    }

    public void putBytesImmutable(String key, byte[] data, String contentType) {
        putBytes(key, data, contentType, ObjectKeys.CACHE_CONTROL_IMMUTABLE);
    }

    public void putBytes(String key, byte[] data, String contentType, String cacheControl) {
        PutObjectRequest.Builder req = PutObjectRequest.builder()
                .bucket(bucket)
                .key(key);
        if (contentType != null && !contentType.isBlank()) {
            req.contentType(contentType);
        }
        if (cacheControl != null && !cacheControl.isBlank()) {
            req.cacheControl(cacheControl);
        }
        s3.putObject(req.build(), RequestBody.fromBytes(data == null ? new byte[0] : data));
    }

    public byte[] getBytes(String key) {
        try (ResponseInputStream<GetObjectResponse> in = openStream(key)) {
            byte[] data = in.readNBytes(MAX_GET_BYTES + 1);
            if (data.length > MAX_GET_BYTES) {
                throw new IllegalStateException("s3 object " + key + " exceeds " + MAX_GET_BYTES + " bytes");
            }
            return data;
        } catch (IOException e) {
            throw new IllegalStateException("read s3 object " + key, e);
        }
    }

    public ResponseInputStream<GetObjectResponse> openStream(String key) {
        return s3.getObject(GetObjectRequest.builder().bucket(bucket).key(key).build());
    }

    public long headSize(String key) {
        HeadObjectResponse resp = s3.headObject(HeadObjectRequest.builder().bucket(bucket).key(key).build());
        return resp.contentLength() == null ? 0L : resp.contentLength();
    }

    public boolean exists(String key) {
        try {
            headSize(key);
            return true;
        } catch (RuntimeException e) {
            if (isNotFound(e)) {
                return false;
            }
            throw e;
        }
    }

    public record ObjectDigest(String sha256Hex, long sizeBytes) {}

    public ObjectDigest objectSha256(String key) {
        try (InputStream in = openStream(key)) {
            MessageDigest md = MessageDigest.getInstance("SHA-256");
            byte[] buf = new byte[128 * 1024];
            long total = 0;
            int n;
            while ((n = in.read(buf)) >= 0) {
                if (n > 0) {
                    md.update(buf, 0, n);
                    total += n;
                }
            }
            return new ObjectDigest(HEX.formatHex(md.digest()), total);
        } catch (IOException | NoSuchAlgorithmException e) {
            throw new IllegalStateException("hash s3 object " + key, e);
        }
    }

    public String createMultipart(String key, String contentType) {
        CreateMultipartUploadRequest.Builder req = CreateMultipartUploadRequest.builder()
                .bucket(bucket)
                .key(key);
        if (contentType != null && !contentType.isBlank()) {
            req.contentType(contentType);
        }
        return s3.createMultipartUpload(req.build()).uploadId();
    }

    public List<Part> listParts(String key, String uploadId) {
        List<Part> all = new ArrayList<>();
        Integer marker = null;
        while (true) {
            ListPartsRequest.Builder req = ListPartsRequest.builder()
                    .bucket(bucket)
                    .key(key)
                    .uploadId(uploadId);
            if (marker != null) {
                req.partNumberMarker(marker);
            }
            ListPartsResponse resp = s3.listParts(req.build());
            if (resp.parts() != null) {
                all.addAll(resp.parts());
            }
            if (!Boolean.TRUE.equals(resp.isTruncated())) {
                return all;
            }
            Integer nextMarker = resp.nextPartNumberMarker();
            if (nextMarker == null || nextMarker.equals(marker)) {
                return all;
            }
            marker = nextMarker;
        }
    }

    public void completeMultipartWithParts(String key, String uploadId, List<CompletedPart> parts) {
        s3.completeMultipartUpload(CompleteMultipartUploadRequest.builder()
                .bucket(bucket)
                .key(key)
                .uploadId(uploadId)
                .multipartUpload(CompletedMultipartUpload.builder().parts(parts).build())
                .build());
    }

    public void abortMultipart(String key, String uploadId) {
        if (key == null || key.isBlank() || uploadId == null || uploadId.isBlank()) {
            return;
        }
        try {
            s3.abortMultipartUpload(AbortMultipartUploadRequest.builder()
                    .bucket(bucket)
                    .key(key)
                    .uploadId(uploadId)
                    .build());
        } catch (RuntimeException e) {
            if (!isNotFound(e)) {
                throw e;
            }
        }
    }

    /**
     * Cleans up task-scoped temporary staging prefixes strictly under {@code tmp/}.
     * Permanent media/upload prefixes MUST go through {@link ObjGcService}.
     */
    public void deleteTmpPrefix(String prefix) {
        if (prefix == null || !prefix.startsWith("tmp/") || prefix.contains("..")) {
            throw new IllegalArgumentException("deleteTmpPrefix only accepts tmp/ prefixes: " + prefix);
        }
        deletePrefixInternal(prefix);
    }

    void abortMultipartUploads(String target, boolean isPrefix) {
        String keyMarker = null;
        String idMarker = null;
        while (true) {
            ListMultipartUploadsRequest.Builder req = ListMultipartUploadsRequest.builder()
                    .bucket(bucket)
                    .prefix(target);
            if (keyMarker != null) {
                req.keyMarker(keyMarker);
            }
            if (idMarker != null) {
                req.uploadIdMarker(idMarker);
            }
            ListMultipartUploadsResponse resp = s3.listMultipartUploads(req.build());
            if (resp.uploads() != null) {
                for (MultipartUpload up : resp.uploads()) {
                    if (up.key() != null && up.uploadId() != null) {
                        if (isPrefix ? up.key().startsWith(target) : up.key().equals(target)) {
                            abortMultipart(up.key(), up.uploadId());
                        }
                    }
                }
            }
            if (!Boolean.TRUE.equals(resp.isTruncated())) {
                return;
            }
            String nextKey = resp.nextKeyMarker();
            String nextId = resp.nextUploadIdMarker();
            if ((nextKey == null && nextId == null)
                    || (Objects.equals(nextKey, keyMarker) && Objects.equals(nextId, idMarker))) {
                return;
            }
            keyMarker = nextKey;
            idMarker = nextId;
        }
    }

    void deleteObjectInternal(String key) {
        try {
            s3.deleteObject(DeleteObjectRequest.builder().bucket(bucket).key(key).build());
        } catch (RuntimeException e) {
            if (!isNotFound(e)) {
                throw e;
            }
        }
    }

    void deletePrefixInternal(String prefix) {
        String token = null;
        while (true) {
            ListObjectsV2Request.Builder req = ListObjectsV2Request.builder()
                    .bucket(bucket)
                    .prefix(prefix);
            if (token != null) {
                req.continuationToken(token);
            }
            ListObjectsV2Response resp = s3.listObjectsV2(req.build());
            if (resp.contents() != null) {
                for (S3Object obj : resp.contents()) {
                    if (obj.key() != null && !obj.key().isEmpty()) {
                        deleteObjectInternal(obj.key());
                    }
                }
            }
            if (!Boolean.TRUE.equals(resp.isTruncated())) {
                return;
            }
            String nextToken = resp.nextContinuationToken();
            if (nextToken == null || nextToken.isEmpty() || nextToken.equals(token)) {
                return;
            }
            token = nextToken;
        }
    }

    public static boolean isNotFound(Throwable t) {
        Throwable cur = t;
        while (cur != null) {
            if (cur instanceof NoSuchKeyException) {
                return true;
            }
            if (cur instanceof S3Exception se) {
                int code = se.statusCode();
                String awsCode = se.awsErrorDetails() != null ? se.awsErrorDetails().errorCode() : "";
                if (code == 404 || "NoSuchKey".equals(awsCode) || "NoSuchUpload".equals(awsCode) || "NotFound".equals(awsCode)) {
                    return true;
                }
            }
            cur = cur.getCause();
        }
        return false;
    }
}
