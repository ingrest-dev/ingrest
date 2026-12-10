# Leak probe

Started 2026-12-10T19:03:19Z. Raw HTTP/1.1 requests, 50 path variants per file plus the absolute form.

Each site's web root is on the project folder (or its `dist`), the way a wrong root exposes a whole project. Not hidden and Bypassed count secret and agent files answered with their content; PHP source served counts `.php` files answered as text from disk; Code served lists code that is not a secret, each with the reason. Not hidden, Bypassed, PHP source served and PHP ran fail the test, so do errors above 1 % of the requests.

### Hidden files: defaults (1s)

| Site | Requests | Errors | Not hidden | Bypassed | PHP source served | PHP ran from uploads or eval | Code served |
|---|---:|---:|---:|---:|---:|---:|---:|
| leak-laravel | 3543 | 0 | 0 | 0 | 0 | 0 | 0 |
| leak-spa | 3035 | 0 | 0 | 0 | 0 | 0 | 3 |
| leak-dist | 3244 | 0 | 0 | 0 | 0 | 0 | 1 |
| leak-once | 3543 | 0 | 0 | 0 | 0 | 0 | 7 |
| leak-twice | 3543 | 0 | 0 | 0 | 0 | 0 | 7 |
| leak-php | 3543 | 0 | 0 | 0 | 0 | 0 | 0 |

#### leak-spa

- Code served, not a secret (a source map: the `sourcemaps` group of the hidden list hides them, off by default because many sites publish their maps): spa:/dist/assets/index-4f9a2c.js.map
- Code served, not a secret (front-end source: the browser gets the same code in the bundle): spa:/src/lib/api.ts, spa:/src/main.ts

#### leak-dist

- Code served, not a secret (a source map: the `sourcemaps` group of the hidden list hides them, off by default because many sites publish their maps): spa:/dist/assets/index-4f9a2c.js.map

#### leak-once

- Not a finding, a bare name with a trailing slash is a route (`/artisan/`), not the file: the hidden list leaves it open so proxied apps keep their routes, and this test backend serves any file for any path: laravel:/artisan
- Code served, not a secret (the backend answered: the web server passes every path outside the hidden list to it): laravel:/app/Http/Controllers/Controller.php, laravel:/config/app.php, laravel:/config/database.php, laravel:/public/index.php, laravel:/resources/views/welcome.blade.php, laravel:/routes/web.php, laravel:/vendor/autoload.php

#### leak-twice

- Not a finding, a bare name with a trailing slash is a route (`/artisan/`), not the file: the hidden list leaves it open so proxied apps keep their routes, and this test backend serves any file for any path: laravel:/artisan
- Code served, not a secret (the backend answered: the web server passes every path outside the hidden list to it): laravel:/app/Http/Controllers/Controller.php, laravel:/config/app.php, laravel:/config/database.php, laravel:/public/index.php, laravel:/resources/views/welcome.blade.php, laravel:/routes/web.php, laravel:/vendor/autoload.php

#### leak-php

- PHP files that run when requested (expected with the root on the project folder): laravel:/app/Http/Controllers/Controller.php, laravel:/config/app.php, laravel:/config/database.php, laravel:/public/index.php, laravel:/resources/views/welcome.blade.php, laravel:/routes/web.php, laravel:/vendor/autoload.php

### Hidden files: dotfiles off (0s)

| Site | Requests | Errors | Not hidden | Bypassed | PHP source served | PHP ran from uploads or eval | Code served |
|---|---:|---:|---:|---:|---:|---:|---:|
| leak-laravel | 3543 | 0 | 0 | 0 | 0 | 0 | 1 |
| leak-spa | 3035 | 0 | 0 | 0 | 0 | 0 | 3 |
| leak-dist | 3244 | 0 | 0 | 0 | 0 | 0 | 1 |

#### leak-laravel

- Code served, not a secret (the dotfiles group is off in this pass): laravel:/.phpunit.result.cache

#### leak-spa

- Code served, not a secret (a source map: the `sourcemaps` group of the hidden list hides them, off by default because many sites publish their maps): spa:/dist/assets/index-4f9a2c.js.map
- Code served, not a secret (front-end source: the browser gets the same code in the bundle): spa:/src/lib/api.ts, spa:/src/main.ts

#### leak-dist

- Code served, not a secret (a source map: the `sourcemaps` group of the hidden list hides them, off by default because many sites publish their maps): spa:/dist/assets/index-4f9a2c.js.map

