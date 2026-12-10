package com.upseek.core;

import jakarta.annotation.PostConstruct;
import java.net.URI;
import java.time.Duration;
import java.util.ArrayList;
import java.util.List;
import org.springframework.boot.context.properties.ConfigurationProperties;
import org.springframework.stereotype.Component;

/**
 * Strongly-typed startup configuration matching golang/config.yaml + UPSEEK_*
 * environment overrides (DESIGN_v2 & DEVELOPMENT.md §4).
 */
@Component
@ConfigurationProperties(prefix = "upseek")
public class UpseekProperties {

    private final Http http = new Http();
    private final Redis redis = new Redis();
    private final S3 s3 = new S3();
    private final Elasticsearch elasticsearch = new Elasticsearch();
    private final Qdrant qdrant = new Qdrant();
    private final Mq mq = new Mq();
    private final Extractor extractor = new Extractor();
    private final Admin admin = new Admin();
    private final Session session = new Session();

    @PostConstruct
    public void validate() {
        validateEndpoint("upseek.s3.endpoint", s3.getEndpoint(), false);
        if (s3.getPublicEndpoint() != null && !s3.getPublicEndpoint().isBlank()) {
            String normalized = validateEndpoint("upseek.s3.public-endpoint", s3.getPublicEndpoint(), true);
            s3.setPublicEndpoint(normalized);
        } else {
            s3.setPublicEndpoint("");
        }
        if (session.getTtl() == null || session.getTtl().isZero() || session.getTtl().isNegative()) {
            throw new IllegalArgumentException("upseek.session.ttl must be positive");
        }
    }

    static String validateEndpoint(String name, String raw, boolean strictOriginOnly) {
        if (raw == null || raw.isBlank()) {
            throw new IllegalArgumentException(name + " is required");
        }
        URI uri;
        try {
            uri = URI.create(raw.trim());
        } catch (IllegalArgumentException e) {
            throw new IllegalArgumentException(name + " must be a valid http(s) URL: " + raw, e);
        }
        String scheme = uri.getScheme();
        if (scheme == null || (!"http".equalsIgnoreCase(scheme) && !"https".equalsIgnoreCase(scheme))) {
            throw new IllegalArgumentException(name + " must use http or https scheme: " + raw);
        }
        if (uri.getHost() == null || uri.getHost().isBlank()) {
            throw new IllegalArgumentException(name + " must include a host: " + raw);
        }
        if (strictOriginOnly) {
            if (uri.getUserInfo() != null && !uri.getUserInfo().isEmpty()) {
                throw new IllegalArgumentException(name + " must not contain userinfo");
            }
            if (uri.getRawQuery() != null || uri.getRawFragment() != null) {
                throw new IllegalArgumentException(name + " must not contain query or fragment");
            }
            String path = uri.getRawPath();
            if (path != null && !path.isEmpty() && !"/".equals(path)) {
                throw new IllegalArgumentException(name + " must not contain a path: " + path);
            }
        }
        String trimmed = raw.trim();
        while (trimmed.endsWith("/")) {
            trimmed = trimmed.substring(0, trimmed.length() - 1);
        }
        return trimmed;
    }

    public Http getHttp() { return http; }
    public Redis getRedis() { return redis; }
    public S3 getS3() { return s3; }
    public Elasticsearch getElasticsearch() { return elasticsearch; }
    public Qdrant getQdrant() { return qdrant; }
    public Mq getMq() { return mq; }
    public Extractor getExtractor() { return extractor; }
    public Admin getAdmin() { return admin; }
    public Session getSession() { return session; }

    public static class Http {
        private boolean cookieSecure = false;
        private List<String> trustedProxies = new ArrayList<>();

        public boolean isCookieSecure() { return cookieSecure; }
        public void setCookieSecure(boolean cookieSecure) { this.cookieSecure = cookieSecure; }
        public List<String> getTrustedProxies() { return trustedProxies; }
        public void setTrustedProxies(List<String> trustedProxies) {
            this.trustedProxies = trustedProxies != null ? trustedProxies : new ArrayList<>();
        }
    }

    public static class Redis {
        private String coreAddr = "127.0.0.1:6380";
        private String cacheAddr = "127.0.0.1:6381";

        public String getCoreAddr() { return coreAddr; }
        public void setCoreAddr(String coreAddr) { this.coreAddr = coreAddr; }
        public String getCacheAddr() { return cacheAddr; }
        public void setCacheAddr(String cacheAddr) { this.cacheAddr = cacheAddr; }
    }

    public static class S3 {
        private String endpoint = "http://127.0.0.1:8333";
        private String publicEndpoint = "";
        private String accessKey = "upseek";
        private String secretKey = "upseeksecret";
        private String region = "us-east-1";
        private String bucket = "upseek";

        public String getEndpoint() { return endpoint; }
        public void setEndpoint(String endpoint) { this.endpoint = endpoint; }
        public String getPublicEndpoint() { return publicEndpoint; }
        public void setPublicEndpoint(String publicEndpoint) { this.publicEndpoint = publicEndpoint; }
        public String getAccessKey() { return accessKey; }
        public void setAccessKey(String accessKey) { this.accessKey = accessKey; }
        public String getSecretKey() { return secretKey; }
        public void setSecretKey(String secretKey) { this.secretKey = secretKey; }
        public String getRegion() { return region; }
        public void setRegion(String region) { this.region = region; }
        public String getBucket() { return bucket; }
        public void setBucket(String bucket) { this.bucket = bucket; }
    }

    public static class Elasticsearch {
        private String url = "http://127.0.0.1:9200";
        private String username = "";
        private String password = "";

        public String getUrl() { return url; }
        public void setUrl(String url) { this.url = url; }
        public String getUsername() { return username; }
        public void setUsername(String username) { this.username = username; }
        public String getPassword() { return password; }
        public void setPassword(String password) { this.password = password; }
    }

    public static class Qdrant {
        private String grpcHost = "127.0.0.1";
        private int grpcPort = 6334;
        private boolean useTls = false;
        private String apiKey = "";

        public String getGrpcHost() { return grpcHost; }
        public void setGrpcHost(String grpcHost) { this.grpcHost = grpcHost; }
        public int getGrpcPort() { return grpcPort; }
        public void setGrpcPort(int grpcPort) { this.grpcPort = grpcPort; }
        public boolean isUseTls() { return useTls; }
        public void setUseTls(boolean useTls) { this.useTls = useTls; }
        public String getApiKey() { return apiKey; }
        public void setApiKey(String apiKey) { this.apiKey = apiKey; }
    }

    public static class Mq {
        private String endpoint = "127.0.0.1:8081";
        private String accessKey = "";
        private String secretKey = "";

        public String getEndpoint() { return endpoint; }
        public void setEndpoint(String endpoint) { this.endpoint = endpoint; }
        public String getAccessKey() { return accessKey; }
        public void setAccessKey(String accessKey) { this.accessKey = accessKey; }
        public String getSecretKey() { return secretKey; }
        public void setSecretKey(String secretKey) { this.secretKey = secretKey; }
    }

    public static class Extractor {
        private String url = "http://127.0.0.1:8103";

        public String getUrl() { return url; }
        public void setUrl(String url) { this.url = url; }
    }

    public static class Admin {
        private String username = "admin";
        private String password = "";

        public String getUsername() { return username; }
        public void setUsername(String username) { this.username = username; }
        public String getPassword() { return password; }
        public void setPassword(String password) { this.password = password; }
    }

    public static class Session {
        private Duration ttl = Duration.ofHours(168);

        public Duration getTtl() { return ttl; }
        public void setTtl(Duration ttl) { this.ttl = ttl; }
    }
}
