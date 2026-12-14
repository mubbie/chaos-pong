# ============================================================
# Chaos Pong — Multi-stage production build
# ============================================================
# Produces a ~30MB image with:
#   /app/chaos-pong   (Go binary)
#   /app/client/dist/ (Vite-built frontend assets)
#
# Build:  docker build -t chaos-pong .
# Run:    docker run -p 8080:8080 -e ALLOWED_ORIGINS=http://localhost:8080 chaos-pong
#         (the image runs with ENV=production, which refuses to start
#         without an explicit ALLOWED_ORIGINS)
# Deploy: Push to Render/Railway/Fly and set PORT via env.
# ============================================================

# --- Stage 1: Build frontend ---
FROM node:22-alpine AS frontend

WORKDIR /build/client
COPY client/package.json client/package-lock.json* ./
RUN npm ci --prefer-offline
COPY client/ ./
RUN npm run build

# --- Stage 2: Build backend ---
FROM golang:1.27-alpine AS backend

WORKDIR /build/backend
COPY backend/go.mod backend/go.sum* ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /chaos-pong main.go

# --- Stage 3: Production image ---
FROM alpine:3.24

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S app && adduser -S -G app -H app

WORKDIR /app

# Copy compiled binary
COPY --from=backend /chaos-pong ./chaos-pong

# Copy built frontend assets
COPY --from=frontend /build/client/dist ./client/dist

# Default env — override at deploy time
# IMPORTANT: Set ALLOWED_ORIGINS to your actual domain(s) before deploying!
# Example: ALLOWED_ORIGINS=https://chaos-pong.example.com
ENV ENV=production \
    PORT=8080 \
    STATIC_DIR=./client/dist

EXPOSE 8080

# The server only reads its files and listens on an unprivileged port.
USER app

CMD ["./chaos-pong"]
