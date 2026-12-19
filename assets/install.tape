# README demo of "One role per person": the password never leaves the person's machine.
# Three steps, two people in one terminal, told apart by the prompt and by the caption: alice runs setup --request,
# the DBA pastes the line she sends into role --from -, alice runs the same command again.
# Prerequisites, done before running `vhs install.tape`:
#   - a postgres-steward-mcp that has `setup --request` and `role --from` on PATH;
#   - the PostgreSQL of demo.tape (Pagila, localhost:5432, database pagila), with no role alice in it. After a take:
#       psql -d pagila -c 'DROP OWNED BY alice' && psql -d pagila -c 'DROP ROLE alice'
#   - psql on PATH, connecting as a superuser with PGUSER=postgres and the machine owner's own ~/.pgpass or trust.
# Run vhs from a clean environment (env -i HOME=... USER=... LOGNAME=... PATH=... vhs install.tape).
# The hidden first lines move HOME to an empty temporary directory, so that setup writes its ~/.pgpass and registers
# the server in the clients' configurations of that directory, not in the machine owner's; psql keeps the real HOME.
# Setup prints one "registered" line and one "skills" line per client it finds on PATH.
# --yes: no prompt to answer, so the command fits one line and the take does not depend on which prompts appear.
# The DBA's step uses the command that setup prints ("The DBA pastes it into: ..."). The line the DBA pastes is the
# one alice got, not typed here: setup runs under `script`, which keeps the terminal and logs what it prints, and
# the hidden wrapper of `role` reads the line from that log, shows it as a paste would and gives it to role --from -
# on its standard input, which it closes 2.5 s later, the time a person takes before Ctrl-D: the paste is on screen
# before the result. vhs can paste only from the system clipboard, which a take would overwrite.
# Height 800: 22 rows with the font size of demo.tape.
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
# The GIF in the repository is a first take, recorded on 2026-12-19 with a binary built from main, against the test
# fixture of the repository (localhost:25990, database pgdba, psql through its container): T1 6.6 s, T2 11.48 s,
# T2P 15.32 s, T3 21.84 s, 30.52 s in all. It shows the path of that binary where a released version shows
# "npx -y postgres-steward-mcp@<version>": record it again once a release has setup --request.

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
Type `REAL_HOME=$HOME BIN=$(command -v postgres-steward-mcp); export HOME=$(mktemp -d); unset PGPASSFILE PGPASSWORD; cd $HOME`
Enter
Type `sent() { sleep 1; grep -a '^alice SCRAM' "$HOME/setup.log" | tail -1 | tr -d '\r' | tee /dev/tty; sleep 2.5; }`
Enter
Type `postgres-steward-mcp() { case $1 in setup) script -q "$HOME/setup.log" "$BIN" "$@";; role) sent | "$BIN" "$@";; *) "$BIN" "$@";; esac; }`
Enter
Type `psql() { HOME=$REAL_HOME PGUSER=postgres command psql -X "$@"; }`
Enter
Type `PS1='alice $ '; clear`
Enter
Sleep 1s
Show

Sleep 500ms
Type "postgres-steward-mcp setup --yes --request postgres://alice@localhost:5432/pagila"
Sleep 500ms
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
Type "postgres-steward-mcp setup --yes --request postgres://alice@localhost:5432/pagila"
Sleep 500ms
Enter
Wait@30s /^alice \$ *$/
Sleep 5s
