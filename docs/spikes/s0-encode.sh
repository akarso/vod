#!/usr/bin/env bash
# s0-encode.sh SRC OUTDIR [PRESET] (spike, nie kod produkcyjny): drabinka dopasowana do źródła, patrz 2026-12-22-s0-encoding.md
set -euo pipefail
src=$1; out=$2; preset=${3:-medium}; mkdir -p "$out"
probe() { ffprobe -v error -select_streams v:0 -show_entries "$1" -of default=nw=1:nk=1 "$src" | head -1; }
w=$(probe stream=width); h=$(probe stream=height); field=$(probe stream=field_order); rate=$(probe stream=r_frame_rate)
rot=$(ffprobe -v error -select_streams v:0 -show_entries stream_side_data=rotation -of default=nw=1:nk=1 "$src" | head -1)
if [ "${rot#-}" = 90 ] || [ "${rot#-}" = 270 ]; then t=$w; w=$h; h=$t; fi      # displayed size after autorotate
hasaudio=$(ffprobe -v error -select_streams a -show_entries stream=index -of csv=p=0 "$src" | head -1)
pre="setsar=1"; case "$field" in tt|bb|tb|bt) pre="bwdif=mode=send_frame,setsar=1";; esac
# rung: box_w box_h bitrate_k ; keep a rung only if fitting the source into its box does not upscale
rungs=("1920 1080 5000" "1280 720 2800" "854 480 1200" "640 360 600")
keep=(); for r in "${rungs[@]}"; do set -- $r; if [ "$w" -ge "$1" ] || [ "$h" -ge "$2" ]; then keep+=("$r"); fi; done
[ ${#keep[@]} -eq 0 ] && keep=("${rungs[-1]}")    # tiny source: one rung at its own size (scale only fits down)
fc="[0:v]fps=$rate,$pre,split=${#keep[@]}"; for i in "${!keep[@]}"; do fc+="[s$i]"; done; fc+=";"
args=(); i=0
for r in "${keep[@]}"; do set -- $r
  fc+="[s$i]scale=w=$1:h=$2:force_original_aspect_ratio=decrease:force_divisible_by=2,setsar=1[v$i];"
  args+=(-map "[v$i]" -c:v libx264 -preset "$preset" -profile:v high -pix_fmt yuv420p
         -force_key_frames "expr:gte(t,n_forced*2)" -sc_threshold 0
         -b:v "${3}k" -maxrate "$(( $3 * 107 / 100 ))k" -bufsize "$(( $3 * 2 ))k" -an "$out/v$2.mp4")
  i=$((i+1)); done
[ -n "$hasaudio" ] && args+=(-map 0:a:0 -c:a aac -b:a 128k -ar 48000 -ac 2 -metadata:s:a:0 language=pol -vn "$out/audio.mp4")
ffmpeg -hide_banner -loglevel error -y -i "$src" -filter_complex "${fc%;}" "${args[@]}"
