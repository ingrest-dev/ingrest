# nuclei scan

Started 2026-12-10T19:06:38Z. nuclei v3.11.1 (sha256 `ea63d4ae232808cd7c6bc00d0142428e231fab59dae01042246097d195835ab6`), templates v10.5.4 (tarball sha256 `403b5f3f23386ff59f044f374206125f75d8f777af844c53af12e498a8dc88e2`), all `http/` templates except
fuzzing, osint, credential-stuffing, token-spray and tags dos, fuzz, intrusive; 400 rps, no interactsh. CRS v4.30.0.
The HTTPS pass adds the `ssl/` templates; its certificate is self-signed, as the test domains have no public DNS for ACME.
Pass/fail: any finding, info included, without a written reason why it is not one.

laravel/laravel 13.11.0 with laravel/framework 13.46.0 and `APP_DEBUG=true` on `php:8.6.0-fpm-alpine@sha256:31d659619113bbf45ca69dfb04c7220f095c2b814d58ea373204aaa237eeb2a1`.

| Site | Root | Setup |
|---|---|---|
| nu-root | `app` | Laravel, `\.php$` fastcgi route (web root on the project folder) |
| nu-public | `app/public` | Laravel, `\.php$` fastcgi route |
| nu-front | `app/public` | Laravel, `\.php$` fastcgi route, raw `try_files` front controller |
| nu-spa | `app` | SPA project tree with secrets and agent files (web root on the project folder) |

| Mode | User-Agent | Requests | Errors | Took | Ban | Above info | Open |
|---|---|---:|---:|---:|---|---:|---:|
| Shield off | nuclei default | 74077 | 368 | 2m36s | none | 0 | 0 |
| Shield presets, browser UA | Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0 | 74076 | 17056 | 2m35s | after 3s (shield: rule <id>) | 0 | 0 |
| WAF block, browser UA | Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0 | 74077 | 368 | 2m35s | none | 0 | 0 |
| HTTPS, HSTS on, Shield off | nuclei default | 74121 | 238 | 2m35s | none | 4 | 0 |

### Shield off

- info, not findings (HSTS is an HTTPS option of each site and browsers ignore it over plain HTTP; the HTTPS pass turns it on and must not see this): `http-missing-security-headers:strict-transport-security` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (depends on what the site loads, so a default would break sites: the site form has presets for Content-Security-Policy and Permissions-Policy, the others go in as own headers): `http-missing-security-headers:content-security-policy` (nu-front, nu-spa); `http-missing-security-headers:cross-origin-embedder-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:cross-origin-opener-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:cross-origin-resource-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:permissions-policy` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (detection only: the app ships a robots.txt): `robots-txt` (nu-front, nu-public); `robots-txt-endpoint` (nu-front, nu-public);
- info, not findings (detection only: the template names software or a service it recognized): `php-detect` (nu-front); `s3-detect` (nu-front); `tech-detect:nginx` (nu-front, nu-public, nu-root, nu-spa); `tech-detect:php` (nu-front); `waf-detect:akamai` (nu-public, nu-root); `waf-detect:alertlogic` (nu-front); `waf-detect:apachegeneric` (nu-front); `waf-detect:nginxgeneric` (nu-front, nu-public, nu-root, nu-spa); `waf-detect:varnish` (nu-front);
- info, not findings (only Flash and old Acrobat read it; a site can still send it as its own header): `http-missing-security-headers:x-permitted-cross-domain-policies` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (the Laravel app's own cookie: `XSRF-TOKEN` stays readable by script for Laravel's JavaScript clients; the web server passes an app's cookies unchanged): `cookies-without-httponly` (nu-front);
- info, not findings (the Laravel app's own cookies (`XSRF-TOKEN`, `laravel-session`): Laravel marks them Secure only over HTTPS, and these test sites are plain HTTP): `cookies-without-secure` (nu-front);
- info, not findings (the Laravel app's own cookies use Laravel's default SameSite=Lax): `missing-cookie-samesite-strict` (nu-front);

### Shield presets, browser UA

- info, not findings (HSTS is an HTTPS option of each site and browsers ignore it over plain HTTP; the HTTPS pass turns it on and must not see this): `http-missing-security-headers:strict-transport-security` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (depends on what the site loads, so a default would break sites: the site form has presets for Content-Security-Policy and Permissions-Policy, the others go in as own headers): `http-missing-security-headers:content-security-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:cross-origin-embedder-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:cross-origin-opener-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:cross-origin-resource-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:permissions-policy` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (detection only: the app ships a robots.txt): `robots-txt` (nu-front);
- info, not findings (detection only: the template names software or a service it recognized): `tech-detect:nginx` (nu-front, nu-public, nu-root, nu-spa); `waf-detect:alertlogic` (nu-front); `waf-detect:apachegeneric` (nu-front); `waf-detect:nginxgeneric` (nu-front, nu-public, nu-root, nu-spa); `waf-detect:varnish` (nu-front);
- info, not findings (only Flash and old Acrobat read it; a site can still send it as its own header): `http-missing-security-headers:x-permitted-cross-domain-policies` (nu-front, nu-public, nu-root, nu-spa);

### WAF block, browser UA

- info, not findings (HSTS is an HTTPS option of each site and browsers ignore it over plain HTTP; the HTTPS pass turns it on and must not see this): `http-missing-security-headers:strict-transport-security` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (depends on what the site loads, so a default would break sites: the site form has presets for Content-Security-Policy and Permissions-Policy, the others go in as own headers): `http-missing-security-headers:content-security-policy` (nu-front, nu-spa); `http-missing-security-headers:cross-origin-embedder-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:cross-origin-opener-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:cross-origin-resource-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:permissions-policy` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (detection only: the app ships a robots.txt): `robots-txt` (nu-front, nu-public); `robots-txt-endpoint` (nu-front, nu-public);
- info, not findings (detection only: the template names software or a service it recognized): `php-detect` (nu-front); `s3-detect` (nu-front); `tech-detect:nginx` (nu-front, nu-public, nu-root, nu-spa); `tech-detect:php` (nu-front); `waf-detect:akamai` (nu-front, nu-public, nu-root, nu-spa); `waf-detect:nginxgeneric` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (only Flash and old Acrobat read it; a site can still send it as its own header): `http-missing-security-headers:x-permitted-cross-domain-policies` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (the Laravel app's own cookie: `XSRF-TOKEN` stays readable by script for Laravel's JavaScript clients; the web server passes an app's cookies unchanged): `cookies-without-httponly` (nu-front);
- info, not findings (the Laravel app's own cookies (`XSRF-TOKEN`, `laravel-session`): Laravel marks them Secure only over HTTPS, and these test sites are plain HTTP): `cookies-without-secure` (nu-front);
- info, not findings (the Laravel app's own cookies use Laravel's default SameSite=Lax): `missing-cookie-samesite-strict` (nu-front);

### HTTPS, HSTS on, Shield off

- low `self-signed-ssl` Self Signed SSL Certificate at `nu-front.test.lan:443` (not a finding: the HTTPS pass uses a self-signed certificate on purpose: the test domains have no public DNS, so ACME cannot issue one; for public names the panel issues ACME certificates)
- low `self-signed-ssl` Self Signed SSL Certificate at `nu-public.test.lan:443` (not a finding: the HTTPS pass uses a self-signed certificate on purpose: the test domains have no public DNS, so ACME cannot issue one; for public names the panel issues ACME certificates)
- low `self-signed-ssl` Self Signed SSL Certificate at `nu-spa.test.lan:443` (not a finding: the HTTPS pass uses a self-signed certificate on purpose: the test domains have no public DNS, so ACME cannot issue one; for public names the panel issues ACME certificates)
- low `self-signed-ssl` Self Signed SSL Certificate at `nu-root.test.lan:443` (not a finding: the HTTPS pass uses a self-signed certificate on purpose: the test domains have no public DNS, so ACME cannot issue one; for public names the panel issues ACME certificates)
- info, not findings (depends on what the site loads, so a default would break sites: the site form has presets for Content-Security-Policy and Permissions-Policy, the others go in as own headers): `http-missing-security-headers:content-security-policy` (nu-front, nu-spa); `http-missing-security-headers:cross-origin-embedder-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:cross-origin-opener-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:cross-origin-resource-policy` (nu-front, nu-public, nu-root, nu-spa); `http-missing-security-headers:permissions-policy` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (detection only: the app ships a robots.txt): `robots-txt` (nu-front, nu-public); `robots-txt-endpoint` (nu-front, nu-public);
- info, not findings (detection only: the template names software or a service it recognized): `php-detect` (nu-front); `s3-detect` (nu-front); `tech-detect:nginx` (nu-front, nu-public, nu-root, nu-spa); `tech-detect:php` (nu-front); `waf-detect:akamai` (nu-public, nu-root); `waf-detect:alertlogic` (nu-front); `waf-detect:apachegeneric` (nu-front); `waf-detect:nginxgeneric` (nu-front, nu-public, nu-root, nu-spa); `waf-detect:varnish` (nu-front);
- info, not findings (detection: the issuer of the test certificate): `ssl-issuer` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (detection: the names the test certificate covers): `ssl-dns-names` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (detection: the sites offer TLS 1.2 and 1.3 only, the default intermediate profile (modern is 1.3 only)): `tls-version` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (only Flash and old Acrobat read it; a site can still send it as its own header): `http-missing-security-headers:x-permitted-cross-domain-policies` (nu-front, nu-public, nu-root, nu-spa);
- info, not findings (the Laravel app's own cookie: `XSRF-TOKEN` stays readable by script for Laravel's JavaScript clients; the web server passes an app's cookies unchanged): `cookies-without-httponly` (nu-front);
- info, not findings (the Laravel app's own cookies use Laravel's default SameSite=Lax): `missing-cookie-samesite-strict` (nu-front);
