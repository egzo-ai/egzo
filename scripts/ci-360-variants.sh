#!/bin/bash
# Throwaway (#360): FORK_ALL in plain docker containers under runsc, with different pids and memory limits.
set -u
docker build -q -t fork360 - <<'D'
FROM docker.io/library/alpine:3
RUN apk add --no-cache python3
CMD ["sleep", "infinity"]
D
FORK='
import os, signal, time
children = []
try:
    for _ in range(200):
        pid = os.fork()
        if pid == 0:
            time.sleep(60)
            os._exit(0)
        children.append(pid)
except OSError as e:
    print("stopped:", e, flush=True)
print(len(children), flush=True)
for pid in children:
    os.kill(pid, signal.SIGKILL)
    os.waitpid(pid, 0)
'
variant() {
	name=$1; shift
	ok=0; bad=0
	for i in 1 2 3 4 5; do
		c=$(docker run -d --name "v360-$name-$i" "$@" fork360)
		sleep 1
		out=$(timeout 120 docker exec "$c" python3 -c "$FORK" 2>&1); rc=$?
		state=$(docker inspect -f 'running={{.State.Running}} oom={{.State.OOMKilled}} exit={{.State.ExitCode}}' "$c")
		echo "VARIANT $name #$i rc=$rc $state id=$c out=$(echo "$out" | tr '\n' ' ' | cut -c1-300)"
		if [ $rc = 0 ]; then ok=$((ok+1)); else bad=$((bad+1)); fi
		docker rm -f "$c" >/dev/null
	done
	echo "VARIANT-SUMMARY $name ok=$ok bad=$bad"
}
variant pids64-mem256 --pids-limit 64 --memory 256m
variant pids64-nomem --pids-limit 64
variant nopids-mem256 --memory 256m
variant pids128-nomem --pids-limit 128
variant pids1000-nomem --pids-limit 1000
