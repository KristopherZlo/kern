FROM node:22-alpine AS web-build
WORKDIR /src
COPY package.json package-lock.json ./
RUN npm ci
COPY index.html tsconfig*.json vite.config.ts ./
COPY public ./public
COPY src ./src
RUN npm run build

FROM golang:1.26.8-alpine AS api-build
WORKDIR /src
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/kern .

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S kern \
    && adduser -S -G kern kern
WORKDIR /app
COPY --from=api-build /out/kern /app/kern
COPY --from=web-build /src/dist /app/web
ENV KERN_ENV=production \
    KERN_SERVER_ADDRESS=0.0.0.0:8080 \
    KERN_WEB_ROOT=/app/web
USER kern
EXPOSE 8080
ENTRYPOINT ["/app/kern"]
