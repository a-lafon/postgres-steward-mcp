"""Writes the overlays of the README demos: the caption bands and the highlight frames of demo.gif,
install.gif and slow-queries.mp4, the video of the "My orders" example.

Used by the post-processing described at the top of assets/demo.tape and assets/install.tape, and by
assets/slow-queries.sh. Needs rsvg-convert.
"""

import subprocess

W = 1640
AMBER, CREAM, GREEN = "#e39a2d", "#ece4d4", "#1e3b36"
DEMO, INSTALL, SLOW = (1256, 1186), (846, 776), (1018, 948)  # height of the published picture, y of its caption band


def amber(text):
    return f"<tspan fill='{AMBER}'>{text}</tspan>"


CAPTIONS = {
    "cap0": (DEMO, "Claude Code on production, through Postgres Steward and a read-only role."),  # until the first frame
    "cap1": (DEMO, "billing-api sent email = " + amber("'mary.smith@example.org'") + ". The agent sees email = " + amber("$1") + "."),
    "cap2": (DEMO, "Ask for the row. PostgreSQL refuses: the role cannot read that table."),
    "cap3": (DEMO, "Test an index without creating it."),
    "icap1": (INSTALL, "Alice's laptop. She asks for a role: her password is generated into her ~/.pgpass."),
    "icap2": (INSTALL, f"Alice sends {amber('this one line')} to the DBA: her role name and a verifier, not her password."),
    "icap3": (INSTALL, f"The DBA's terminal. {amber('The line')} is pasted: it names the role, so role alice is created."),
    "icap4": (INSTALL, "Alice's laptop, same command: the password is read from ~/.pgpass. Connected, read-only."),
    "scap1": (SLOW, "An online shop, 15 million orders. This query lists one customer's orders."),
    "scap2": (SLOW, f"It takes {amber('2 seconds')}. That is why the “My orders” page is slow."),
    "scap3": (SLOW, "We ask Claude. Its access to the database is read-only."),
    "scap4": (SLOW, f"It finds the culprit: {amber('99.8% of the query time')} goes to this one query."),
    "scap5": (SLOW, f"It simulates an index, {amber('without creating it')}, to check that it would help."),
    "scap6": (SLOW, f"It writes {amber('the command')}. It does not run it."),
    "scap7": (SLOW, f"A person checks {amber('the command')} and runs it."),
    "scap8": (SLOW, "The index is built in 39 seconds. The shop stays open meanwhile."),
    "scap9": (SLOW, f"Same query, same result: {amber('2 seconds before, 0.014 seconds after')}."),
}
# x, y, width, height of each frame, measured on the published takes. ibox1 and ibox2 are around the same line, on
# alice's screen and then on the DBA's.
FRAMES = {
    "box1": (DEMO, (133, 421, 782, 34)),
    "box2": (DEMO, (133, 603, 1452, 156)),
    "box3": (DEMO, (133, 573, 1027, 34)),
    "ibox1": (INSTALL, (46, 457, 1548, 66)),
    "ibox2": (INSTALL, (46, 119, 1548, 66)),
    "sbox1": (SLOW, (118, 894, 84, 42)),
    "sbox2": (SLOW, (78, 606, 1466, 70)),
    "sbox3": (SLOW, (196, 312, 1310, 36)),
    "sbox4": (SLOW, (118, 894, 98, 42)),
    "sbox5": (SLOW, (702, 516, 334, 30)),
}


def write(name, h, body):
    svg = f"<svg xmlns='http://www.w3.org/2000/svg' width='{W}' height='{h}'>{body}</svg>"
    subprocess.run(["rsvg-convert", "-o", f"{name}.png"], input=svg.encode(), check=True)


for name, ((h, band_y), text) in CAPTIONS.items():
    write(name, h, f"<rect x='0' y='{band_y}' width='{W}' height='{h - band_y}' fill='{GREEN}'/>"
          f"<text x='{W // 2}' y='{band_y + 36}' text-anchor='middle' dominant-baseline='middle' "
          f"font-family='Menlo' font-size='28' fill='{CREAM}' xml:space='preserve'>{text}</text>")
for name, ((h, _), (x, y, w, fh)) in FRAMES.items():
    write(name, h, f"<rect x='{x}' y='{y}' width='{w}' height='{fh}' rx='8' fill='{AMBER}' fill-opacity='0.10' "
          f"stroke='{AMBER}' stroke-width='3'/>")
# slow-queries.mp4 opens on a title, which is also what the player shows before the click, and says when it is sped up.
write("stitle", SLOW[0], f"<rect width='{W}' height='{SLOW[0]}' fill='{GREEN}'/>"
      f"<g font-family='Menlo' text-anchor='middle' xml:space='preserve'>"
      f"<text x='{W // 2}' y='420' font-size='60' fill='{CREAM}'>A slow “My orders” page</text>"
      f"<text x='{W // 2}' y='565' font-size='96' fill='{AMBER}'>2 s → 0.014 s</text>"
      f"<text x='{W // 2}' y='680' font-size='32' fill='{CREAM}'>An AI agent finds the missing index. A person creates it.</text></g>")
write("sspeed", SLOW[0], f"<rect x='1490' y='50' width='96' height='52' rx='8' fill='{AMBER}'/>"
      f"<text x='1538' y='87' font-family='Menlo' font-size='32' font-weight='bold' text-anchor='middle' fill='{GREEN}'>×2</text>")
