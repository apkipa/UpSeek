package com.upseek.system.auth;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.upseek.core.ErrorCodes;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import java.util.Map;
import org.springframework.beans.factory.ObjectProvider;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.http.MediaType;
import org.springframework.security.config.annotation.method.configuration.EnableMethodSecurity;
import org.springframework.security.config.annotation.web.builders.HttpSecurity;
import org.springframework.security.config.annotation.web.configurers.AbstractHttpConfigurer;
import org.springframework.security.config.http.SessionCreationPolicy;
import org.springframework.security.crypto.bcrypt.BCryptPasswordEncoder;
import org.springframework.security.crypto.password.PasswordEncoder;
import org.springframework.security.web.SecurityFilterChain;
import org.springframework.security.web.authentication.UsernamePasswordAuthenticationFilter;

/**
 * Stateless Spring Security 6 chain: disables container sessions, CSRF (SPA uses
 * SameSite=Lax HttpOnly session cookie + same-origin proxy), and form/basic auth;
 * plugs in {@link SessionAuthFilter} and emits Go-compatible JSON on auth failures.
 */
@Configuration
@EnableMethodSecurity
public class SecurityConfig {

    @Bean
    public PasswordEncoder passwordEncoder() {
        return new BCryptPasswordEncoder();
    }

    @Bean
    public SecurityFilterChain securityFilterChain(
            HttpSecurity http, ObjectMapper mapper, ObjectProvider<RedisSessionStore> sessionStoreProvider)
            throws Exception {
        http.csrf(AbstractHttpConfigurer::disable)
                .formLogin(AbstractHttpConfigurer::disable)
                .httpBasic(AbstractHttpConfigurer::disable)
                .logout(AbstractHttpConfigurer::disable)
                .sessionManagement(sm -> sm.sessionCreationPolicy(SessionCreationPolicy.STATELESS))
                .authorizeHttpRequests(auth -> auth
                        .requestMatchers(
                                "/healthz",
                                "/readyz",
                                "/actuator/health",
                                "/actuator/prometheus",
                                "/api/v1/auth/login")
                        .permitAll()
                        .anyRequest()
                        .authenticated())
                .exceptionHandling(ex -> ex
                        .authenticationEntryPoint((req, resp, e) ->
                                writeError(resp, mapper, HttpServletResponse.SC_UNAUTHORIZED, ErrorCodes.UNAUTHORIZED))
                        .accessDeniedHandler((req, resp, e) ->
                                writeError(resp, mapper, HttpServletResponse.SC_FORBIDDEN, ErrorCodes.FORBIDDEN)));

        RedisSessionStore store = sessionStoreProvider.getIfAvailable();
        if (store != null) {
            http.addFilterBefore(new SessionAuthFilter(store), UsernamePasswordAuthenticationFilter.class);
        }
        return http.build();
    }

    private static void writeError(HttpServletResponse resp, ObjectMapper mapper, int status, String code)
            throws IOException {
        resp.setStatus(status);
        resp.setContentType(MediaType.APPLICATION_JSON_VALUE);
        mapper.writeValue(resp.getOutputStream(), Map.of("error", code));
    }
}
