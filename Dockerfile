# Build stage: the root module needs go.work and the pkg/ module beside it,
# so the whole repository is copied.
FROM golang:1.25 AS build
WORKDIR /src
COPY . .
# A static binary needs no C library, so the final stage can be almost empty.
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/linkforged ./cmd/linkforged

# Final stage: no toolchain, no shell, a non-root user.
FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/linkforged /linkforged
USER nonroot:nonroot
EXPOSE 7070
# Exec form: linkforged is PID 1 and receives the SIGTERM of docker stop
# itself, instead of a shell that would not pass it on.
ENTRYPOINT ["/linkforged"]
