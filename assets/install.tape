# README demo of "One role per person": the password never leaves the person's machine.
# Three steps, two people in one terminal, told apart by the prompt and by the caption: alice runs setup --request,
# the DBA pastes the line she sends into role --from -, alice runs the same command again.
# Prerequisites, done before running `vhs install.tape`:
#   - npx (Node.js 18 or later), claude and codex on PATH, and a published postgres-steward-mcp that has
#     `setup --request` and `role --from` (1.1.0 or later);
#   - a PostgreSQL in a container named steward-install-gif, published on localhost:5433 (5432 was taken on the
#     machine of the take), with the Pagila schema in database pagila and no role alice in it:
#       docker build --build-arg PG_MAJOR=17 -t steward-install-gif testdata/docker
#       docker run -d --name steward-install-gif -p 127.0.0.1:5433:5432 -e POSTGRES_PASSWORD=... \
#         -e POSTGRES_DB=pagila steward-install-gif postgres -c shared_preload_libraries=pg_stat_statements
#       psql() { docker exec -i steward-install-gif psql -X -U postgres -d pagila "$@"; }
#       psql < pagila-schema.sql      # of pagila-v3.1.0
#       psql -c 'CREATE EXTENSION pg_stat_statements' -c 'CREATE EXTENSION hypopg' \
#         -c 'REVOKE CREATE ON SCHEMA public FROM PUBLIC' -c 'REVOKE EXECUTE ON FUNCTION rewards_report FROM PUBLIC'
#     The two REVOKE and the two extensions keep alice's second run to its ✓ lines: Pagila's dump grants CREATE on
#     schema public to everyone and has one SECURITY DEFINER function, and setup warns about each. After a take:
#       psql -c 'DROP OWNED BY alice' -c 'DROP ROLE alice'
# Run vhs from a clean environment (env -i HOME=... USER=... LOGNAME=... PATH=... vhs install.tape).
# The hidden first lines move HOME to an empty temporary directory, so that setup writes its ~/.pgpass and registers
# the server in the clients' configurations of that directory, not in the machine owner's. They also run npx once,
# so that the download of the package is not in the take, and silence npm's notice of a new npm version.
# Setup prints one "registered" line and one "skills" line per client it finds on PATH.
# The command is the one of the README, without --yes: with it the line is 96 columns long for the 93 of this
# terminal. Setup asks its two questions, and the tape answers each with Enter.
# The DBA's step uses the command that setup prints ("The DBA pastes it into: ..."); a hidden function runs it through
# npx, the DBA of the take having no installed binary. The line the DBA pastes is the one alice got, not typed here:
# setup runs under `script`, which keeps the terminal and logs what it prints, and the hidden wrapper of `role` reads
# the line from that log, shows it as a paste would and gives it to role --from - on its standard input, which it
# closes 2.5 s later, the time a person takes before Ctrl-D: the paste is on screen before the result. vhs can paste
# only from the system clipboard, which a take would overwrite. psql is the one of the container.
# Height 800: 21 rows with the font size of demo.tape.
#
# Post-processing (vhs writes install-raw.gif, 1640x800): a band with one caption per moment and an amber frame
# around the line that travels, on alice's screen and then on the DBA's, as in demo.gif.
#   python3 assets/demo-overlays.py      # writes icap1..4.png and ibox1..2.png among others (needs rsvg-convert)
#   ffmpeg -i install-raw.gif -i icap1.png -i icap2.png -i icap3.png -i icap4.png -i ibox1.png -i ibox2.png \
#     -filter_complex "[0]crop=1640:776:0:0,pad=1640:846:0:0:color=0x1e3b36[b];[b][1]overlay=enable='lt(t,T1)'[c1];
#      [c1][2]overlay=enable='between(t,T1,T2)'[c2];[c2][3]overlay=enable='between(t,T2,T3)'[c3];
#      [c3][4]overlay=enable='gte(t,T3)'[c4];[c4][5]overlay=enable='between(t,T1,T2)'[d1];
#      [d1][6]overlay=enable='between(t,T2P,T3)',split[x][y];[x]palettegen=max_colors=256:stats_mode=diff[p];
#      [y][p]paletteuse=dither=none:diff_mode=rectangle" assets/install.gif
# T1 is 2 s after setup's output appears, T2 and T3 are the times the DBA's step and alice's second step start (the
# screen is cleared), T2P the time the pasted line appears. Measure them on the take, with the positions of the two
# frames in demo-overlays.py:
#   ffmpeg -i install-raw.gif -vf "select='gt(scene,0.02)',showinfo" -f null -
# The GIF in the repository was recorded on 2026-12-20 with postgres-steward-mcp 1.1.0 from npm, against
# PostgreSQL 17.12: T1 8.5 s, T2 13.36 s, T2P 17.24 s, T3 23.64 s, 35.4 s in all.

Output install-raw.gif

Set Shell "bash"
Set Width 1640
Set Height 800
Set FontSize 26
Set Padding 32
Set Margin 24
Set MarginFill "#1e3b36"
Set WindowBar Colorful
Set BorderRadius 10
Set TypingSpeed 25ms
Set Framerate 25

Hide
Type `export HOME=$(mktemp -d) NPM_CONFIG_UPDATE_NOTIFIER=false; unset PGPASSFILE PGPASSWORD; cd $HOME; command npx -y postgres-steward-mcp --version >/dev/null`
Enter
Type `sent() { sleep 1; grep -a '^alice SCRAM' "$HOME/setup.log" | tail -1 | tr -d '\r' | tee /dev/tty; sleep 2.5; }`
Enter
Type `npx() { case $3 in setup) script -q "$HOME/setup.log" npx "$@";; *) command npx "$@";; esac; }`
Enter
Type `postgres-steward-mcp() { sent | command npx -y postgres-steward-mcp "$@"; }`
Enter
Type `psql() { docker exec -i steward-install-gif psql -X -U postgres "$@"; }`
Enter
Type `PS1='alice $ '; clear`
Enter
Wait@60s /^alice \$ *$/
Sleep 1s
Show

Sleep 500ms
Type "npx -y postgres-steward-mcp setup --request postgres://alice@localhost:5433/pagila"
Sleep 500ms
Enter
Wait@30s /Configure .*\[Y\/n\]/
Sleep 800ms
Enter
Wait@30s /skills\? \[Y\/n\]/
Sleep 800ms
Enter
Wait@30s /^alice \$ *$/
Sleep 7s

Hide
Type `PS1='dba $ '; clear`
Enter
Sleep 1s
Show
Sleep 500ms
Type "postgres-steward-mcp role --from - | psql -v ON_ERROR_STOP=1 -d pagila"
Sleep 500ms
Enter
Wait@20s /^dba \$ *$/
Sleep 4s

Hide
Type `PS1='alice $ '; clear`
Enter
Sleep 1s
Show
Sleep 500ms
Type "npx -y postgres-steward-mcp setup --request postgres://alice@localhost:5433/pagila"
Sleep 500ms
Enter
Wait@30s /Configure .*\[Y\/n\]/
Sleep 800ms
Enter
Wait@30s /skills\? \[Y\/n\]/
Sleep 800ms
Enter
Wait@30s /^alice \$ *$/
Sleep 5s
