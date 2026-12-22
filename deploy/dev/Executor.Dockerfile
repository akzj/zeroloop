FROM bash:5.2 AS shell
RUN cp -L /usr/lib/libncursesw.so.6 /tmp/libncursesw.so.6

FROM python:3-alpine
COPY --from=shell /usr/local/bin/bash /bin/bash
COPY --from=shell /tmp/libncursesw.so.6 /usr/lib/libncursesw.so.6
