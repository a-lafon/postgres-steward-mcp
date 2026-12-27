#!/usr/bin/env bash
# Films the DBeaver scenes of slow-queries.mp4, the video of the README's "My orders" example, and cuts it. The Claude
# scene comes from slow-queries.tape.
# Usage, from an empty working directory, with the shop of examples/slow-queries/demo.sh up:
#   vhs .../assets/slow-queries.tape      # first, while the index does not exist; writes claude.mp4
#   .../assets/slow-queries.sh screen     # DBeaver on a virtual screen, in a container that knows only the shop
#   .../assets/slow-queries.sh film       # writes s1.mkv (slow query), s2.mkv (CREATE INDEX), s3.mkv (fast query)
#   .../assets/slow-queries.sh cut        # writes slow-queries.mp4 (needs rsvg-convert)
#   docker rm -f steward-film
# The clicks are positions on the 2560x1440 screen, for the DBeaver version below on arm64. `screen` ends with a
# picture, screen.png: look at it before filming.
# The times in `cut`, and the captions and frames of demo-overlays.py, were measured on the published take: DBeaver
# showed 1.98 s before, 39 s for the index and 0.014 s after. Measure them again after a new take.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
shop=steward-slow-queries
screen=steward-film
index=orders_customer_id_created_at_idx

psql() { docker exec "$shop" psql -X -q -At -U postgres -d shop -c "$1"; }

# inside runs the script on its standard input in the filming container, after these helpers.
inside() {
  { cat <<'LIB'
click() { xdotool mousemove "$1" "$2" click 1; sleep "${3:-1}"; }
glide() { # to x y, in half a second
  eval "$(xdotool getmouselocation --shell)"
  for i in $(seq 20); do e=$((i * (40 - i))); xdotool mousemove $((X + ($1 - X) * e / 400)) $((Y + ($2 - Y) * e / 400)); sleep .02; done
}
paste() { xclip -selection clipboard >/dev/null; xdotool key ctrl+v; sleep .5; xdotool key Escape; }
shot() { ffmpeg -nostdin -v error -y -f x11grab -video_size 2560x1440 -i :9 -frames:v 1 "/film/$1"; }
rec() { ffmpeg -nostdin -v error -y -f x11grab -framerate 20 -video_size 2000x1160 -i :9+2,+20 -c:v libx264 -preset ultrafast -qp 0 "/film/$1" & rec=$!; sleep .8; }
stop() { sleep .3; kill -INT $rec; wait $rec || true; }
QUERY='-- "My orders" page, customer 4242
select id, created_at, status, total_cents, items
from shop.orders
where customer_id = 4242
order by created_at desc
limit 20;'
LIB
    cat; } | docker exec -i -e DISPLAY=:9 "$screen" bash -s
}

# visitors <seconds> <visits per second>: 3 customers on the site, so that DBeaver is the fourth, as in demo.sh.
visitors() {
  docker exec -i "$shop" pgbench -n -c 3 -R "$2" -T "$1" -f /dev/stdin -U postgres shop \
    <"$here/../examples/slow-queries/workload.pgbench" >/dev/null 2>&1 || true
}

screen() {
  docker build -q -t "$screen" - >/dev/null <<'DOCKERFILE'
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
    xvfb openbox xdotool xclip ffmpeg dbus-x11 ca-certificates curl \
    libgtk-3-0t64 libwebkit2gtk-4.1-0 adwaita-icon-theme fonts-dejavu-core \
  && rm -rf /var/lib/apt/lists/*
RUN curl -fsSL https://github.com/dbeaver/dbeaver/releases/download/26.3.1/dbeaver-ce-26.3.1-linux-aarch64.tar.gz | tar xz -C /opt
RUN useradd -m demo
USER demo
DOCKERFILE
  docker exec -u root "$shop" sh -c 'grep -q shop-db /etc/hosts || echo "127.0.0.1 shop-db" >>/etc/hosts'
  docker run -d --name "$screen" --network "container:$shop" --shm-size=1g -v "$PWD:/film" \
    -e DISPLAY=:9 -e GDK_SCALE=2 -e GTK_THEME=Adwaita "$screen" bash -c '
      Xvfb :9 -screen 0 2560x1440x24 & sleep 1; openbox &
      exec dbus-run-session /opt/dbeaver/dbeaver -nosplash -data ~/ws -con "driver=postgresql|name=shop|host=shop-db|port=5432|database=shop|user=postgres|password=demo|savePassword=true|save=true|connect=true"' >/dev/null
  inside <<'STEPS'
xdotool search --sync --onlyvisible --name '^Product Configuration' >/dev/null; sleep 3
next() { click 1232 964 1.5; }
next; click 515 581 .4                                  # appearance: simplified navigator
next; for y in 461 513 565; do click 515 $y .4; done    # features: no AI, commercial drivers or DataDam
next; click 475 427 .5                                  # no usage statistics
next; click 515 461 .4; click 515 650 .4                # no sample database, no tip of the day
click 1465 966 8
click 1485 628 12                                       # download the PostgreSQL driver
w=$(xdotool search --onlyvisible --name '^DBeaver 26' | head -1)
xdotool windowsize "$w" 2000 1160 windowmove "$w" 0 0; sleep 2
click 110 359 .5; xdotool key ctrl+bracketright; sleep 4
printf %s "$QUERY" | paste
for y in 194 244; do click 818 40 .7; click 880 194 .7; click 1435 $y; done   # Window > Appearance: hide both bars
xdotool mousemove 660 104 click --repeat 2 --delay 80 1; sleep 1.5            # editor only
click 1200 620 .5
click 106 176 .3; click 1300 500 6; click 1548 824 .6    # first run, without waiting for the tooltip; close the Value panel
# No row limit: with one, DBeaver asks for the rows in batches and PostgreSQL does not run the query in parallel.
xdotool mousemove 1640 1072 click --repeat 3 --delay 60 1; sleep .3; xdotool type 0; xdotool key Return; sleep 3
shot screen.png
STEPS
}

film() {
  local building visiting
  psql "DROP INDEX IF EXISTS shop.$index"
  inside <<'STEPS'
click 252 690; click 1200 400 .3; xdotool key ctrl+a; printf %s "$QUERY" | paste   # close the result, reset the text
STEPS
  visitors 18 10 & visiting=$!
  sleep 3
  inside <<'STEPS'
xdotool mousemove 1300 500; rec s1.mkv; sleep 1
glide 106 176; sleep .4; click 106 176 .5; glide 1300 470; sleep 7; stop
STEPS
  wait "$visiting"
  visitors 150 0.5 & visiting=$!
  rm -f built
  inside <<STEPS & building=$!
xdotool mousemove 1300 470; rec s2.mkv; sleep .5
glide 600 336; xdotool click 1 key End Return Return; sleep .6
printf %s 'create index concurrently $index on shop.orders (customer_id, created_at);' | paste; sleep 1.2
glide 106 176; sleep .4; click 106 176 .5; glide 1300 520
until [ -e /film/built ]; do sleep .3; done; sleep 3; stop
STEPS
  until [ "$(psql "SELECT indisvalid FROM pg_index WHERE indexrelid = to_regclass('shop.$index')")" = t ]; do sleep 1; done
  sleep 1
  touch built
  wait "$building"
  inside <<'STEPS'
xdotool mousemove 1300 520; rec s3.mkv; sleep .5
glide 600 268; click 600 268 .6; glide 106 176; sleep .4; click 106 176 .5; glide 1300 520; sleep 4; stop
STEPS
  docker exec "$shop" pkill -INT pgbench
  wait "$visiting"
  rm -f built
}

# dbeaver <input> <from> <to> <label>: one DBeaver scene, with rounded corners, on the green background.
dbeaver() {
  echo "[$1]trim=$2:$3,setpts=PTS-STARTPTS,fps=25,scale=1592:924:flags=lanczos,format=rgba[$4s];
    [$4s][m$4]alphamerge[$4r];color=0x1e3b36:s=1640x1018:r=25[$4g];[$4g][$4r]overlay=24:24:shortest=1,format=yuv420p,setsar=1[$4];"
}

cut() {
  local graph i=6 n=0 at overlay inputs=(-i s1.mkv -i claude.mp4 -i s2.mkv -i s3.mkv -i mask.png -loop 1 -framerate 25 -t 3 -i stitle.png)
  python3 "$here/demo-overlays.py"
  rsvg-convert -o mask.png <<<"<svg xmlns='http://www.w3.org/2000/svg' width='1592' height='924'><rect width='1592' height='924'/><rect width='1592' height='924' rx='10' fill='white'/></svg>"
  graph="[4]format=gray,split=4[mA][mC][mD][mE];$(dbeaver 0 0.5 9.0 A)$(dbeaver 2 0.8 8.0 C)$(dbeaver 2 44.7 46.2 D)$(dbeaver 3 1.15 9.0 E)"
  # The question is typed (B1), the search runs twice as fast (B2), the picture stops on its finding to leave 5 s to read
  # it (B3), and the rest follows (B4).
  graph+="[1]fps=25,
    crop=1640:948:0:0,pad=1640:1018:0:0:color=0x1e3b36,format=yuv420p,setsar=1,split=4[b1][b2][b3][b4];
    [b1]trim=0.8:3.1,setpts=PTS-STARTPTS[B1];[b2]trim=3.1:12.48,setpts=(PTS-STARTPTS)/2,fps=25[B2];
    [b3]trim=12.48:15.12,setpts=PTS-STARTPTS,tpad=stop_mode=clone:stop_duration=2.36[B3];[b4]trim=15.12:27.8,setpts=PTS-STARTPTS[B4];
    [5]format=yuv420p,setsar=1[T];[T][A][B1][B2][B3][B4][C][D][E]concat=n=9[v0];"
  for overlay in scap1:3:7.55 scap2:7.55:11.5 scap3:11.5:18.5 scap4:18.5:23.5 scap5:23.5:28.7 scap6:28.7:36.2 \
    scap7:36.2:43.4 scap8:43.4:47.4 scap9:47.4:99 \
    sbox1:7.55:11.5 sspeed:13.8:18.5 sbox5:18.5:23.5 sbox2:28.7:36.2 sbox3:37.8:43.4 sbox4:47.4:99; do
    IFS=: read -ra at <<<"$overlay"
    inputs+=(-i "${at[0]}.png")
    graph+="[v$n][$i]overlay=enable='gte(t,${at[1]})*lt(t,${at[2]})'[v$((n + 1))];"
    i=$((i + 1)) n=$((n + 1))
  done
  ffmpeg -v error -y "${inputs[@]}" -filter_complex "${graph%;}" -map "[v$n]" \
    -c:v libx264 -crf 18 -pix_fmt yuv420p -movflags +faststart slow-queries.mp4
}

case "${1:-}" in
  screen | film | cut) "$1" ;;
  *) sed -n '2,9s/^# //p' "$0" >&2; exit 2 ;;
esac
