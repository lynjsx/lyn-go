#!/bin/bash
# Rebuild the app and restart it on 127.0.0.1:9250
D=/private/tmp/claude-501/s/977337805110/scratchpad/doc-challenge
export PATH="$D/bin-go:/opt/homebrew/bin:$PATH"
cd $D/lyn-go-app
pid=$(lsof -nP -t -iTCP:9250 -sTCP:LISTEN); [ -n "$pid" ] && kill $pid && sleep 0.3
lyn check || exit 1
set -o pipefail; lyn build --out=./dist/app 2>&1 | tail -20 || exit 1
(LYN_ADDR=127.0.0.1:9250 ${EXTRA_ENV} ./dist/app >> $D/go-server.log 2>&1 &)
for i in $(seq 1 50); do curl -s -o /dev/null http://127.0.0.1:9250/ && break; sleep 0.1; done
echo started
