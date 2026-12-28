FROM golang:1.27-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /epimetheus ./cmd/epimetheus
FROM gcr.io/distroless/static-debian12
COPY --from=build /epimetheus /epimetheus
VOLUME /data
ENV EPIMETHEUS_DIR=/data
# SECURITY: the proxy listens on 0.0.0.0 inside the container and has NO authentication.
# Never publish this port on a public interface. Bind it to loopback or a trusted network:
#   docker run -p 127.0.0.1:8787:8787 -v epimetheus-data:/data epimetheus
EXPOSE 8787
ENTRYPOINT ["/epimetheus"]
CMD ["proxy","start","--host","0.0.0.0","--ui-port","0"]
