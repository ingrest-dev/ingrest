#!/bin/sh
set -eu
rclone=${RCLONE:?set RCLONE to the pinned rclone binary}
out=internal/backups/rclone/providers.json
want="rclone v$(go run ./cmd/toolsums -version rclone)"
version=$("$rclone" version | head -n 1)
test "$version" = "$want" || { echo "expected $want, got $version" >&2; exit 1; }
"$rclone" config providers | jq --tab '
  [ .[]
    | select(.Name as $n | ["webdav","smb","ftp","swift","azureblob","azurefiles","google cloud storage","mega","koofr","seafile","storj","mailru","opendrive","filescom","qingstor","quatrix","sia","hdfs","netstorage","filen","filefabric","drive","dropbox","onedrive","box","pcloud","yandex","hidrive","zoho","huaweidrive","jottacloud","kdrive","protondrive","pikpak","internxt","crypt"] | index($n))
    | { name: .Name,
        options: [ .Options[]
          | { name: .Name, help: (.Help | split("\n")[0]), type: .Type, default: (.DefaultStr // ""),
              required: .Required, password: .IsPassword, advanced: .Advanced, hidden: (.Hide != 0), exclusive: .Exclusive,
              provider: (.Provider // ""),
              examples: [ (.Examples // [])[] | { value: .Value, help: (.Help | split("\n")[0]) } ] } ] } ]
  | sort_by(.name)' > "$out"
"$rclone" config providers | jq -r '.[].Name' | sort > internal/backups/rclone/backends.txt
echo "wrote $out and internal/backups/rclone/backends.txt"
