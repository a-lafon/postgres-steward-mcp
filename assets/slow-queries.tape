# The Claude scene of the README's "My orders" video. slow-queries.sh films the DBeaver scenes around it and cuts the video.
# Prerequisites, done before running `vhs slow-queries.tape`:
#   - examples/slow-queries/demo.sh up, and not `bench`: it creates the index the scene is about;
#   - ~/shop holds a .mcp.json registering the server as "postgres-steward" with the URI that `up` prints, the
#     repository's skills/ in .claude/skills, a .claude/settings.json allowing mcp__postgres-steward and Skill, and a
#     CLAUDE.md (the demo project's own instructions) that reads, word for word:
#       Before each check, say in one short sentence what you are checking and why. Then explain the result to someone who is not a database expert: at most three short sentences, then the DDL to run in backticks on its own line. No tables, no headings, no lists, no introduction.
#     It makes the investigation visible and keeps the answer in the frame;
#   - ~/shop was opened once in Claude Code, to accept the folder.
# Run vhs from a clean environment (env -i HOME=... USER=... LOGNAME=... PATH=... vhs slow-queries.tape): a Claude Code
# session started with the variables of another one does not behave as a new one.
# The scene is not paused while Claude works: it took 17 s on the published take. The recording goes on for a fixed
# 55 s and slow-queries.sh keeps the part that matters.

Output claude.mp4

Set Shell "bash"
Set Width 1640
Set Height 972
Set FontSize 26
Set Padding 32
Set Margin 24
Set MarginFill "#1e3b36"
Set WindowBar Colorful
Set BorderRadius 10
Set TypingSpeed 25ms
Set Framerate 25

Hide
Type `cd ~/shop && clear && DISABLE_AUTOUPDATER=1 CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=false claude --model sonnet --effort medium --permission-mode manual --setting-sources project --settings '{"claudeMdExcludes":["**/.claude/CLAUDE.md"]}' --strict-mcp-config --mcp-config .mcp.json`
Enter
Wait+Screen@60s /effort/
Sleep 3s
Show

Sleep 1s
Type "Find the slowest queries and suggest safe index improvements"
Sleep 500ms
Enter
Sleep 55s
