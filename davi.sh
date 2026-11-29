#!/usr/bin/env bash
#
# davi.sh — "DAVI <3" spinning in 3D, drawn with TUI box-drawing characters.
#
# donut.c-style z-buffered 3D math, but the extruded pixel-font slab is
# rendered with the classic line/edge characters every TUI app uses:
#   ╔═╗║╚╝╠╣╩╦╬  frame traced around the slab silhouette
#   ─ │ ·        interior hatching, direction follows the surface normal
#
# Monochrome, fills your terminal (tracks resizes), measures the real
# character-cell aspect ratio so it never looks stretched.
#
# Modes:
#   default    static, facing you — letters do a stadium-wave juggle D→A→V→I→<3
#   SWING=1    gentle readable sway
#   FULLSPIN=1 wild donut tumble
#
# Usage:
#   ./davi.sh                      # Ctrl-C to quit
#   DELAY=0.03 ./davi.sh           # frame rate
#   TEXT="DYL <3" ./davi.sh        # any text (font has D A V I < 3 space)
#   ASPECT=2.4 ./davi.sh           # override cell height/width (else measured)
#   FRAMES=60 ./davi.sh            # render N frames then exit (for testing)

set -u
COLS=${DAVI_COLS:-$(tput cols 2>/dev/null || echo 80)}
LINES=${DAVI_LINES:-$(tput lines 2>/dev/null || echo 24)}
DELAY=${DELAY:-0.03}
FRAMES=${FRAMES:-0}
TEXT=${TEXT:-"DAVI <3"}
SWING=${SWING:-0}
FULLSPIN=${FULLSPIN:-0}

# Measure the real character-cell aspect (height/width in pixels) so nothing
# is stretched: ask the terminal via XTWINOPS 'CSI 16 t'. Falls back to 2.0.
aspect=2.0
if [ -z "${ASPECT:-}" ] && [ -t 0 ]; then
  old=$(stty -g 2>/dev/null) && {
    stty raw -echo min 0 time 3 2>/dev/null
    printf '\033[16t'
    rep=""
    IFS= read -r -t 0.4 -d 't' rep </dev/tty 2>/dev/null || rep=""
    stty "$old" 2>/dev/null
    n1=${rep#*\[}; n1=${n1%%;*}
    rest=${rep#*\[}; rest=${rest#*;}
    a=${rest%%;*}; b=${rest##*;}
    case $n1 in
      6) aspect=$(awk -v a="$a" -v b="$b" 'BEGIN{printf "%.2f",(b>0?a/b:2)}') ;;
      4) aspect=$(awk -v a="$a" -v b="$b" -v L="$LINES" -v C="$COLS" \
                'BEGIN{printf "%.2f",(b>0&&C>0?(a/L)/(b/C):2)}') ;;
    esac
    case $aspect in ''|*[!0-9.]*) aspect=2.0 ;; esac
    awk -v a="$aspect" 'BEGIN{exit !(a>=1.3 && a<=4.5)}' || aspect=2.0
  }
fi
[ -n "${ASPECT:-}" ] && aspect=$ASPECT

tty=0; [ -t 0 ] && tty=1

cleanup() { printf '\033[?25h\033[0m\033[2J\033[H'; }
trap cleanup INT TERM EXIT

printf '\033[?25l\033[2J'

awk -v COLS="$COLS" -v LINES="$LINES" -v DELAY="$DELAY" \
    -v FRAMES="$FRAMES" -v TEXT="$TEXT" \
    -v ASP="$aspect" -v TTY="$tty" -v SWING="$SWING" -v FULLSPIN="$FULLSPIN" '
function addGlyph(g, spec,    rr, r) {
  split(spec, rr, "|")
  gw[g] = length(rr[1])
  for (r = 1; r <= length(rr); r++) font[g "." r] = rr[r]
}
function abs2(x) { return x < 0 ? -x : x }
function fit() {                     # per-frame: fill the terminal, keep proportions
  xb = 20 * abs2(cB) + 2.5 * abs2(sB)           # max |xB| over the slab
  zb2 = 20 * abs2(sB) + 2.5 * abs2(cB)          # max |zB| over the slab
  yb = 3 * abs2(cA) + zb2 * abs2(sA) + 2.6      # max |yA2| + juggle-wave margin
  dMin = 60 - (3.5 * abs2(sA) + zb2 * abs2(cA))
  if (dMin < 10) dMin = 10
  perB = 40 / dMin
  sw = 0.97 * COLS / (2 * xb * perB)            # width fit
  sh = 0.90 * LINES * ASP / (2 * yb * perB)     # height fit, aspect-corrected
  scale = (sw < sh ? sw : sh)
  if (scale > 12) scale = 12
  if (scale < 1.5) scale = 1.5
}
function retune() {                  # supersampling budget + rebuild + center
  smx = 0.97 * COLS / (40 * 0.7)     # largest scale the swing will hit (~B=0)
  SS = 2
  while (SS < 5 && smx * 0.7 / SS > 1.2) SS++
  buildVoxels()
  cx = int(COLS / 2); cy = int(LINES / 2)
}
function buildVoxels(    m, g, r, c, row, up, down, left, right, dy, dx) {
  k = 0
  for (m = 1; m <= NT; m++) {
    g = gch[m]
    gccx[m] = gpen[m] + (gwide[m] - 1) / 2 - (W - 1) / 2
    for (r = 1; r <= 7; r++) {
      row = font[g "." r]
      for (c = 1; c <= gwide[m]; c++) {
        if (substr(row, c, 1) != "X") continue
        up    = (r > 1   && substr(font[g "." (r - 1)], c,     1) == "X")
        down  = (r < 7   && substr(font[g "." (r + 1)], c,     1) == "X")
        left  = (c > 1   && substr(row,                  c - 1, 1) == "X")
        right = (c < gwide[m] && substr(row,             c + 1, 1) == "X")
        eflag = (up && down && left && right) ? 0 : 1
        if (!up)        { enx0 = 0;  eny0 = 1  }
        else if (!down) { enx0 = 0;  eny0 = -1 }
        else if (!left) { enx0 = -1; eny0 = 0  }
        else            { enx0 = 1;  eny0 = 0  }
        # supersample each font pixel into SS x SS voxels (smooth edges)
        for (dy = 0; dy < SS; dy++) {
          for (dx = 0; dx < SS; dx++) {
            k++
            px[k] = c - 1 + (dx + 0.5) / SS - 0.5 - (gwide[m] - 1) / 2
            py[k] = 3 - (r - 1) - ((dy + 0.5) / SS - 0.5)
            pg[k] = m
            ex[k] = eflag; enx[k] = enx0; eny[k] = eny0
          }
        }
      }
    }
  }
  NPX = k
}
BEGIN {
  # ---- 7-row pixel font (ASCII only; safe for substr/length) ----
  addGlyph("D", "XXXXX.|X....X|X....X|X....X|X....X|X....X|XXXXX.")
  addGlyph("A", "..XX..|.X..X.|X....X|XXXXXX|X....X|X....X|X....X")
  addGlyph("V", "X....X|X....X|X....X|X....X|.X..X.|.X..X.|..XX..")
  addGlyph("I", "XXX|.X.|.X.|.X.|.X.|.X.|XXX")
  addGlyph(" ", "...|...|...|...|...|...|...")
  addGlyph("<", "...X|..X.|.X..|X...|.X..|..X.|...X")
  addGlyph("3", ".XXXX.|X....X|.....X|..XXX.|.....X|X....X|.XXXX.")

  # ---- TUI line/edge characters (literals, printed raw, never split) ----
  HZ = "─"; DZ = "═"; VT = "│"; DV = "║"; DT = "·"
  KTL = "╔"; KTR = "╗"; KBL = "╚"; KBR = "╝"
  T_L = "╠"; T_R = "╣"; T_U = "╩"; T_D = "╦"; X4 = "╬"

  # ---- pass 1: glyph layout ----
  NT = length(TEXT)
  pen = 0
  for (m = 1; m <= NT; m++) {
    ch = substr(TEXT, m, 1)
    gpen[m] = pen; gwide[m] = gw[ch]; gch[m] = ch
    gheart[m] = (ch == "<" || ch == "3") ? 1 : 0
    pen += gw[ch] + 1
  }
  W = pen - 1

  # ---- world / camera ----
  DEPTH = 6; D0 = 60; FOCAL = 40
  if (ASP + 0 < 1.3 || ASP + 0 > 4.5) ASP = 2
  retune()

  BIG = 1e9

  fr = 0
  while (1) {
    # live terminal-resize tracking
    ch = 0
    if (TTY && fr % 15 == 0) {
      pc1 = "tput cols 2>/dev/null || echo 80"
      pc2 = "tput lines 2>/dev/null || echo 24"
      if ((pc1 | getline ncol) > 0 && (ncol + 0) != COLS && ncol + 0 > 10) { COLS = ncol + 0; ch = 1 }
      close(pc1)
      if ((pc2 | getline nlin) > 0 && (nlin + 0) != LINES && nlin + 0 > 5) { LINES = nlin + 0; ch = 1 }
      close(pc2)
      if (ch) { retune(); printf "\033[2J" }
    }

    t = fr * DELAY
    if (FULLSPIN) { A = 0.4 + t * 1.1; B = 0.5 + t * 2.0 }                     # donut tumble
    else if (SWING) { A = 0.22 + 0.25 * sin(t * 1.2 + 1); B = 1.1 * sin(t * 2.4) }  # sway
    else { A = 0.10 + 0.06 * sin(t * 0.6); B = 0.05 * sin(t * 0.45) }          # static, facing you
    cA = cos(A); sA = sin(A); cB = cos(B); sB = sin(B)
    fit()

    NC = COLS * LINES
    for (i = 0; i < NC; i++) { zb[i] = BIG; nax[i] = 2; nl[i] = 0 }

    # ---- rasterize shell voxels with a z-buffer (donut.c style) ----
    for (k2 = 1; k2 <= NPX; k2++) {
      m = pg[k2]
      sc = 1
      if (gheart[m]) sc = 1 + 0.09 * sin(t * 4)          # heartbeat squash
      x0 = gccx[m] + px[k2] * sc
      ph = t % 7.0                                       # wave burst, pause, repeat
      wsp = (ph / 3.6) * 8.85 - (m - 1) * 0.95           # travels D -> 3 in 3.6s
      if (wsp < 0) wv = 0                                # wave not arrived yet
      else {
        if (wsp > 3.14159) wsp = 3.14159                 # pop done: rest at baseline
        wv = sin(wsp); wv = wv * wv
      }
      y0 = py[k2] * sc + 2.0 * wv
      for (z = 0; z < DEPTH; z++) {
        if      (z == DEPTH - 1) { nx = 0; ny = 0; nz = 1;  ax0 = 2 }  # front face
        else if (z == 0)         { nx = 0; ny = 0; nz = -1; ax0 = 2 }  # back face
        else if (ex[k2]) { nx = enx[k2]; ny = eny[k2]; nz = 0; ax0 = (enx[k2] != 0 ? 0 : 1) }
        else                     continue                              # hidden interior
        z0 = z - (DEPTH - 1) / 2
        xB = x0 * cB + z0 * sB
        zB = -x0 * sB + z0 * cB
        yA2 = y0 * cA - zB * sA
        zA2 = y0 * sA + zB * cA
        d = zA2 + D0
        per = FOCAL / d
        xp = int(cx + 0.5 + xB * scale * per)
        yp = int(cy + 0.5 - yA2 * scale * per / ASP)   # minus: terminal y grows down
        if (xp < 0 || xp >= COLS || yp < 0 || yp >= LINES) continue
        cell = yp * COLS + xp
        if (d >= zb[cell]) continue
        nxB = nx * cB + nz * sB
        nzB = -nx * sB + nz * cB
        nyA = ny * cA - nzB * sA
        nzA = ny * sA + nzB * cA
        dot = 0.32 * nxB + 0.45 * nyA - 0.83 * nzA   # light from camera side
        if (dot < 0) dot = 0
        zb[cell] = d
        axn = abs2(nxB); ayn = abs2(nyA); azn = abs2(nzA)
        nax[cell] = (axn > ayn && axn > azn) ? 0 : (ayn > azn ? 1 : 2)
        nl[cell] = 0.30 + 0.70 * dot
      }
    }

    # ---- compose: silhouette border (╔═╗...) + normal-hatched interior ----
    frame = ""
    for (r2 = 0; r2 < LINES; r2++) {
      line = ""
      for (c2 = 0; c2 < COLS; c2++) {
        i2 = r2 * COLS + c2
        if (zb[i2] >= BIG) { line = line " "; continue }
        hU = (r2 > 0        && zb[i2 - COLS] < BIG)
        hD = (r2 < LINES - 1 && zb[i2 + COLS] < BIG)
        hL = (c2 > 0        && zb[i2 - 1] < BIG)
        hR = (c2 < COLS - 1 && zb[i2 + 1] < BIG)
        nmiss = (!hU) + (!hD) + (!hL) + (!hR)
        if (nmiss == 0) {                               # interior: hatch by normal
          if (nax[i2] == 2)      chh = HZ
          else if (nax[i2] == 0) chh = VT
          else                   chh = DT
          if (nl[i2] < 0.22) chh = " "
        } else if (nmiss == 4) chh = X4
        else if (nmiss == 3) {                          # dead end
          chh = (hL || hR) ? DZ : DV
        } else if (nmiss == 2) {                        # corner / straight
          if      (!hU && !hD) chh = DZ
          else if (!hL && !hR) chh = DV
          else if (!hU && !hL) chh = KTL
          else if (!hU && !hR) chh = KTR
          else if (!hD && !hL) chh = KBL
          else                 chh = KBR
        } else {                                        # tee
          if      (!hU) chh = T_U
          else if (!hD) chh = T_D
          else if (!hL) chh = T_L
          else          chh = T_R
        }
        line = line chh
      }
      if (r2 < LINES - 1) frame = frame line "\n"
      else                frame = frame line
    }
    printf "\033[H%s", frame
    fflush("")
    fr++
    if (FRAMES > 0 && fr >= FRAMES) exit
    system("sleep " DELAY)
  }
  exit
}
' /dev/null
