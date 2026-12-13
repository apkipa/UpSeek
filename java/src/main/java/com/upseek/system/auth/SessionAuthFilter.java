package com.upseek.system.auth;

import com.upseek.core.RequestIdFilter;
import jakarta.servlet.FilterChain;
import jakarta.servlet.ServletException;
import jakarta.servlet.http.Cookie;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import java.util.ArrayList;
import java.util.List;
import org.springframework.security.authentication.UsernamePasswordAuthenticationToken;
import org.springframework.security.core.GrantedAuthority;
import org.springframework.security.core.authority.SimpleGrantedAuthority;
import org.springframework.security.core.context.SecurityContextHolder;
import org.springframework.web.filter.OncePerRequestFilter;

/**
 * Resolves {@code upseek_session} Cookie or {@code Authorization: Bearer <sid>}
 * from redis-core and populates Spring SecurityContext with hierarchical RBAC
 * authorities (ADMIN implies MEMBER and VIEWER; MEMBER implies VIEWER).
 * Wired exclusively inside {@link SecurityConfig} (not {@code @Component}) so
 * Servlet container does not double-register it outside the Security filter chain.
 */
public class SessionAuthFilter extends OncePerRequestFilter {

    private final RedisSessionStore sessionStore;

    public SessionAuthFilter(RedisSessionStore sessionStore) {
        this.sessionStore = sessionStore;
    }

    @Override
    protected void doFilterInternal(HttpServletRequest req, HttpServletResponse resp, FilterChain chain)
            throws ServletException, IOException {
        SessionPrincipal principal = resolvePrincipal(req);
        if (principal != null) {
            req.setAttribute(RequestIdFilter.ATTR_USER_ID, principal.userId());
            UsernamePasswordAuthenticationToken auth = new UsernamePasswordAuthenticationToken(
                    principal, null, authoritiesFor(principal.role()));
            SecurityContextHolder.getContext().setAuthentication(auth);
        }
        chain.doFilter(req, resp);
    }

    private SessionPrincipal resolvePrincipal(HttpServletRequest req) {
        String cookieSid = extractCookieSessionId(req);
        if (cookieSid != null) {
            SessionPrincipal p = sessionStore.get(cookieSid);
            if (p != null) {
                return p;
            }
        }
        String bearerSid = extractBearerSessionId(req);
        if (bearerSid != null && !bearerSid.equals(cookieSid)) {
            return sessionStore.get(bearerSid);
        }
        return null;
    }

    private static String extractCookieSessionId(HttpServletRequest req) {
        Cookie[] cookies = req.getCookies();
        if (cookies != null) {
            for (Cookie c : cookies) {
                if (RedisSessionStore.SESSION_COOKIE.equals(c.getName())
                        && c.getValue() != null
                        && !c.getValue().isBlank()) {
                    return c.getValue().trim();
                }
            }
        }
        return null;
    }

    private static String extractBearerSessionId(HttpServletRequest req) {
        String header = req.getHeader("Authorization");
        if (header != null && header.length() > 7 && header.regionMatches(true, 0, "Bearer ", 0, 7)) {
            String token = header.substring(7).trim();
            if (!token.isEmpty()) {
                return token;
            }
        }
        return null;
    }

    static List<GrantedAuthority> authoritiesFor(UserRole role) {
        List<GrantedAuthority> list = new ArrayList<>(3);
        if (role.atLeast(UserRole.VIEWER)) {
            list.add(new SimpleGrantedAuthority("ROLE_VIEWER"));
        }
        if (role.atLeast(UserRole.MEMBER)) {
            list.add(new SimpleGrantedAuthority("ROLE_MEMBER"));
        }
        if (role.atLeast(UserRole.ADMIN)) {
            list.add(new SimpleGrantedAuthority("ROLE_ADMIN"));
        }
        return list;
    }
}
