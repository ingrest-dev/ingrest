-- +goose Up

CREATE TABLE ssh_login_stats (
    hour DATETIME NOT NULL,
    username TEXT NOT NULL,
    ip TEXT NOT NULL,
    method TEXT NOT NULL,
    count INTEGER NOT NULL,
    PRIMARY KEY (hour, username, ip, method)
);

CREATE TABLE ssh_failure_stats (
    hour DATETIME NOT NULL,
    ip TEXT NOT NULL,
    count INTEGER NOT NULL,
    PRIMARY KEY (hour, ip)
);

-- +goose Down

DROP TABLE ssh_failure_stats;
DROP TABLE ssh_login_stats;
