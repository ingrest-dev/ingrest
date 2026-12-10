# WordPress site

The leak probe and nuclei against one WordPress site on the web server.

## Leak probe

Started 2026-12-10T19:21:04Z. Raw HTTP/1.1 requests, 50 path variants per file plus the absolute form.

Each site's web root is on the project folder (or its `dist`), the way a wrong root exposes a whole project. Not hidden and Bypassed count secret and agent files answered with their content; PHP source served counts `.php` files answered as text from disk; Code served lists code that is not a secret, each with the reason. Not hidden, Bypassed, PHP source served and PHP ran fail the test, so do errors above 1 % of the requests.

### Hidden files: defaults (3s)

| Site | Requests | Errors | Not hidden | Bypassed | PHP source served | PHP ran from uploads or eval | Code served |
|---|---:|---:|---:|---:|---:|---:|---:|
| wp | 3203 | 0 | 0 | 0 | 0 | 0 | 0 |

#### wp

- PHP files that run when requested (expected with the root on the project folder): wp:/wp-content/plugins/probe-plugin/probe-plugin.php, wp:/wp-content/themes/probe/functions.php


## nuclei scan

Started 2026-12-10T19:22:09Z. nuclei v3.11.1 (sha256 `ea63d4ae232808cd7c6bc00d0142428e231fab59dae01042246097d195835ab6`), templates v10.5.4 (tarball sha256 `403b5f3f23386ff59f044f374206125f75d8f777af844c53af12e498a8dc88e2`), all `http/` templates except
fuzzing, osint, credential-stuffing, token-spray and tags dos, fuzz, intrusive; 400 rps, no interactsh. CRS v4.30.0.
Pass/fail: any finding, info included, without a written reason why it is not one.

WordPress 7.1.5 (`wordpress:7.1.5-php8.5-fpm-alpine@sha256:7d161794e2fec88472eaa641a83e6a391e2dc5246b57932946e75e1069de5c10`), MariaDB 11.8.10, installed with wp-cli, pretty permalinks, one page; site `wp`: root on the WordPress folder, `\.php$` fastcgi route, raw `try_files $uri $uri/ /index.php?$args` front controller, default security headers. Bait files from backup plugins, editors and agents in the tree.

| Mode | User-Agent | Requests | Errors | Took | Ban | Above info | Open |
|---|---|---:|---:|---:|---|---:|---:|
| Shield off | nuclei default | 18531 | 92 | 1m34s | none | 1 | 0 |
| Shield presets, browser UA | Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0 | 18520 | 1936 | 43s | after 4s (shield: 100 error responses) | 0 | 0 |
| WAF block, browser UA | Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0 | 18531 | 92 | 1m18s | none | 1 | 0 |

### Shield off

- low `wp-user-enum` WordPress REST API User Enumeration at `http://wp.test.lan/wp-json/wp/v2/users/` (not a finding: WordPress core, not the panel: its REST API lists the authors of published posts; WordPress settings or a plugin close it)
- info, not findings (HSTS is an HTTPS option of each site and browsers ignore it over plain HTTP; the HTTPS pass turns it on and must not see this): `http-missing-security-headers:strict-transport-security` (wp);
- info, not findings (WordPress core, not the panel: WordPress ships readme.html and license.txt; the `docs` group of the hidden list hides them, off by default): `wordpress-readme-file` (wp); `wp-license-file` (wp);
- info, not findings (WordPress core, not the panel: author archives and feeds name the authors of published posts): `wordpress-rdf-user-enum` (wp); `wordpress-user-enum` (wp);
- info, not findings (WordPress core, not the panel: its XML-RPC endpoint is on by default; WordPress settings or a plugin turn it off): `wordpress-xmlrpc-detect` (wp); `wordpress-xmlrpc-listmethods` (wp);
- info, not findings (WordPress core, not the panel: wp-links-opml.php lists the site's links): `wp-links-opml` (wp);
- info, not findings (depends on what the site loads, so a default would break sites: the site form has presets for Content-Security-Policy and Permissions-Policy, the others go in as own headers): `http-missing-security-headers:content-security-policy` (wp); `http-missing-security-headers:cross-origin-embedder-policy` (wp); `http-missing-security-headers:cross-origin-opener-policy` (wp); `http-missing-security-headers:cross-origin-resource-policy` (wp); `http-missing-security-headers:permissions-policy` (wp);
- info, not findings (detection only: the app ships a robots.txt): `robots-txt` (wp); `robots-txt-endpoint` (wp);
- info, not findings (detection only: the template names software or a service it recognized): `metatag-cms` (wp); `php-detect` (wp); `tech-detect:nginx` (wp); `tech-detect:php` (wp); `waf-detect:nginxgeneric` (wp); `wordpress-akismet` (wp); `wordpress-detect` (wp); `wordpress-login` (wp); `wordpress-passive-detection` (wp); `wordpress-theme-detect:twentytwentyfive` (wp);
- info, not findings (only Flash and old Acrobat read it; a site can still send it as its own header): `http-missing-security-headers:x-permitted-cross-domain-policies` (wp);
- info, not findings (the script comes from the scanned site itself, which already serves the page; integrity hashes guard scripts from other hosts such as CDNs): `missing-sri` (wp);

### Shield presets, browser UA

- info, not findings (HSTS is an HTTPS option of each site and browsers ignore it over plain HTTP; the HTTPS pass turns it on and must not see this): `http-missing-security-headers:strict-transport-security` (wp);
- info, not findings (depends on what the site loads, so a default would break sites: the site form has presets for Content-Security-Policy and Permissions-Policy, the others go in as own headers): `http-missing-security-headers:content-security-policy` (wp); `http-missing-security-headers:cross-origin-embedder-policy` (wp); `http-missing-security-headers:cross-origin-opener-policy` (wp); `http-missing-security-headers:cross-origin-resource-policy` (wp); `http-missing-security-headers:permissions-policy` (wp);
- info, not findings (detection only: the template names software or a service it recognized): `tech-detect:nginx` (wp); `waf-detect:nginxgeneric` (wp); `wordpress-detect` (wp);
- info, not findings (only Flash and old Acrobat read it; a site can still send it as its own header): `http-missing-security-headers:x-permitted-cross-domain-policies` (wp);

### WAF block, browser UA

- low `wp-user-enum` WordPress REST API User Enumeration at `http://wp.test.lan/wp-json/wp/v2/users/` (not a finding: WordPress core, not the panel: its REST API lists the authors of published posts; WordPress settings or a plugin close it)
- info, not findings (HSTS is an HTTPS option of each site and browsers ignore it over plain HTTP; the HTTPS pass turns it on and must not see this): `http-missing-security-headers:strict-transport-security` (wp);
- info, not findings (WordPress core, not the panel: WordPress ships readme.html and license.txt; the `docs` group of the hidden list hides them, off by default): `wordpress-readme-file` (wp); `wp-license-file` (wp);
- info, not findings (WordPress core, not the panel: author archives and feeds name the authors of published posts): `wordpress-rdf-user-enum` (wp); `wordpress-user-enum` (wp);
- info, not findings (WordPress core, not the panel: its XML-RPC endpoint is on by default; WordPress settings or a plugin turn it off): `wordpress-xmlrpc-detect` (wp);
- info, not findings (WordPress core, not the panel: wp-links-opml.php lists the site's links): `wp-links-opml` (wp);
- info, not findings (depends on what the site loads, so a default would break sites: the site form has presets for Content-Security-Policy and Permissions-Policy, the others go in as own headers): `http-missing-security-headers:content-security-policy` (wp); `http-missing-security-headers:cross-origin-embedder-policy` (wp); `http-missing-security-headers:cross-origin-opener-policy` (wp); `http-missing-security-headers:cross-origin-resource-policy` (wp); `http-missing-security-headers:permissions-policy` (wp);
- info, not findings (detection only: the app ships a robots.txt): `robots-txt` (wp); `robots-txt-endpoint` (wp);
- info, not findings (detection only: the template names software or a service it recognized): `metatag-cms` (wp); `php-detect` (wp); `tech-detect:nginx` (wp); `tech-detect:php` (wp); `waf-detect:akamai` (wp); `waf-detect:nginxgeneric` (wp); `wordpress-akismet` (wp); `wordpress-detect` (wp); `wordpress-login` (wp); `wordpress-passive-detection` (wp); `wordpress-theme-detect:twentytwentyfive` (wp);
- info, not findings (only Flash and old Acrobat read it; a site can still send it as its own header): `http-missing-security-headers:x-permitted-cross-domain-policies` (wp);
- info, not findings (the script comes from the scanned site itself, which already serves the page; integrity hashes guard scripts from other hosts such as CDNs): `missing-sri` (wp);
