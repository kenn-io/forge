FROM debian:trixie-slim
RUN apt-get update \
  && apt-get install -y --no-install-recommends ca-certificates curl git procps sqlite3 tmux \
  && rm -rf /var/lib/apt/lists/*
COPY kenn-forge rebootsim fake-agent /usr/local/bin/
RUN useradd --uid 1000 --create-home sim && install -d -o sim -g sim /data
ENV SHELL=/bin/bash
USER 1000:1000
CMD ["sleep", "infinity"]
