"""Writes the overlays of the README demos: the caption bands and the highlight frames of demo.gif and install.gif.

Used by the post-processing described at the top of assets/demo.tape and assets/install.tape. Needs rsvg-convert.
"""

import subprocess

W = 1640
AMBER, CREAM, GREEN = "#e39a2d", "#ece4d4", "#1e3b36"
DEMO, INSTALL = (1256, 1186), (846, 776)  # height of the published GIF, y of its caption band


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
}
# x, y, width, height of each frame, measured on the published takes. ibox1 and ibox2 are around the same line, on
# alice's screen and then on the DBA's.
FRAMES = {
    "box1": (DEMO, (133, 421, 782, 34)),
    "box2": (DEMO, (133, 603, 1452, 156)),
    "box3": (DEMO, (133, 573, 1027, 34)),
    "ibox1": (INSTALL, (46, 457, 1548, 66)),
    "ibox2": (INSTALL, (46, 119, 1548, 66)),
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
