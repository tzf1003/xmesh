# Build context produced by release.py server-context after signature verification.
FROM scratch
ARG TARGETARCH
ARG VERSION
LABEL org.opencontainers.image.title="xmesh-server" org.opencontainers.image.version="${VERSION}"
COPY --chmod=0555 xmesh-server-${VERSION}-linux-${TARGETARCH} /xmesh-server
USER 65532:65532
ENTRYPOINT ["/xmesh-server"]
