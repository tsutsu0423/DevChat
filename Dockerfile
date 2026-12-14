# ビルド用
FROM golang:1.25 AS build
WORKDIR /src
COPY go.mod go.sum ./
# 依存だけ先に取得(キャッシュが効いて2回目以降を速くするため)
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -o /gochat .
# 画像の保存先にする空のフォルダ。実行用のイメージには mkdir がない（distroless）ので、ここで作って写す
RUN mkdir -p /out/uploads

# 実行用
FROM gcr.io/distroless/static-debian12
WORKDIR /app
COPY --from=build /gochat ./gochat
COPY templates ./templates
COPY static ./static
# 画像の保存先。アプリは nonroot（ユーザー番号 65532）で動くので、持ち主を nonroot にして書き込めるようにする。
# docker-compose.yml の volume を初めてつなぐとき、Docker はこのフォルダの持ち主もそのまま volume に写す
COPY --from=build --chown=65532:65532 /out/uploads /app/uploads
EXPOSE 4001
USER nonroot:nonroot
ENTRYPOINT ["./gochat"]
