# Signed stream links (ADR-004), included by the /stream/ locations in vod.conf.
# The link is /stream/<exp>/<sig>/<sid>/<asset>/<dir>/<file>; vod signs
# md5("<exp><sid><asset><dir> <secret>") and nginx checks it here.
# No secret (systemd: missing value in vod-stream-secret.inc) refuses everything.
if ($vod_stream_secret = "") { return 403; }
secure_link $sig,$exp;
secure_link_md5 "$secure_link_expires$sid$asset$dir $vod_stream_secret";
if ($secure_link = "") { return 403; }   # bad signature
if ($secure_link = "0") { return 410; }  # expired: the player renews the link
alias /srv/vod/storage/encoded/$asset/$dir/$rest;
disable_symlinks on from=/srv/vod/storage/encoded;
types {
    application/vnd.apple.mpegurl m3u8;
    application/dash+xml          mpd;
    video/mp4                     mp4 m4s;
    text/vtt                      vtt;
}
default_type application/octet-stream;
add_header X-Content-Type-Options nosniff always;
# No signature in the logs: a logged link could be replayed until it expires.
# The error log would print the request line (with the signature) for a missing
# or unreadable file, so it gets only crit; vod doctor reports permission problems.
access_log /var/log/nginx/access.log vod_stream;
log_not_found off;
error_log /var/log/nginx/error.log crit;
