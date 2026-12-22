#!/usr/bin/env bash
# s0-package.sh INDIR OUTDIR (spike, nie kod produkcyjny) — CMAF (fMP4) segments, 6 s, HLS + DASH manifests
set -euo pipefail
in=$(realpath "$1"); mkdir -p "$2"; out=$(realpath "$2")
streams=()
for f in "$in"/v*.mp4; do r=$(basename "$f" .mp4)  # rungs s0-encode.sh made: v<box height>
  streams+=("in=/in/$r.mp4,stream=video,init_segment=/out/$r/init.mp4,segment_template=/out/$r/\$Number\$.m4s,playlist_name=$r/index.m3u8")
done
[ -f "$in/audio.mp4" ] && streams+=("in=/in/audio.mp4,stream=audio,init_segment=/out/audio/init.mp4,segment_template=/out/audio/\$Number\$.m4s,playlist_name=audio/index.m3u8,hls_group_id=audio,hls_name=main,language=pl")
docker run --rm --user "$(id -u):$(id -g)" -v "$in:/in:ro" -v "$out:/out" google/shaka-packager:latest \
  packager "${streams[@]}" --segment_duration 6 --default_language pl --generate_static_live_mpd \
  --hls_master_playlist_output /out/master.m3u8 --mpd_output /out/manifest.mpd
