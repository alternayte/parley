# The scrub tools of the parley image, for tests on hosts without them.
FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends libimage-exiftool-perl qpdf \
 && rm -rf /var/lib/apt/lists/*
CMD ["sleep", "infinity"]
