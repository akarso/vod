# Shared by every location that proxies to the app (included from vod.conf). The app's
# per-IP sign-in limits trust X-Real-IP, so keep these lines in one place. Named .inc,
# not .conf: copied into conf.d/ or sites-enabled/ it would be read at http level and
# nginx would refuse to start ("proxy_pass" directive is not allowed here).
proxy_pass http://vod_app;
proxy_http_version 1.1;
proxy_set_header Connection "";
proxy_set_header Host $http_host;
proxy_set_header X-Real-IP $remote_addr;
# Appends to a client-supplied X-Forwarded-For. The app does not read it today;
# if it ever does (RealIP), trust only the last hop or use X-Real-IP.
proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
proxy_set_header X-Forwarded-Proto $scheme;
