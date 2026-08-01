# Secure Microservices Architecture & API Gateway

A Go-based microservices system featuring JWT authentication, Redis-backed rate limiting, an API gateway, PostgreSQL persistence, and full observability with Prometheus, Grafana, and OpenTelemetry.

## Architecture

```
                         Client
                           |
                           v
                  +----------------+
                  |  API Gateway   |
                  |----------------|
                  | Reverse Proxy  |
                  | Rate Limiting |
                  | OpenTelemetry |
                  | Metrics       |
                  +----------------+
                     /          \
                    /            \
                   v              v
          +--------------+  +--------------+
          | Auth Service |  | Task Service |
          |--------------|  |--------------|
          | JWT Auth     |  | Task CRUD    |
          | Refresh      |  | User Scope   |
          | bcrypt       |  | JWT Verify   |
          +--------------+  +--------------+
                 |                 |
                 v                 v
             PostgreSQL        PostgreSQL
                 |
               Redis
```

## Features

### Authentication Service
- User registration and login
- bcrypt password hashing
- JWT access tokens
- Refresh token rotation
- Token revocation with Redis
- Stateless authentication between services

Endpoints:

```
POST /register
POST /login
POST /refresh
POST /logout
```

### Task Service
User-scoped task management protected by JWT authentication.

Features:
- Create and retrieve tasks
- Verify token ownership
- Isolate user data

Endpoints:

```
GET  /tasks
POST /tasks
```

### API Gateway

Custom Go reverse proxy using `httputil.ReverseProxy`.

Responsibilities:
- Routes requests to internal services
- Redis-backed rate limiting
- Centralized telemetry
- Request tracing

Example routes:

```
/login
/register
/logout
/refresh
/tasks
```

## Security

- JWT signed with HS256
- Short-lived access tokens
- Refresh token rotation
- Password hashing with bcrypt
- Redis token revocation
- User-level authorization checks

## Observability

### Prometheus
Collects application metrics:
- Request rate
- Errors
- Latency
- Service health

### Grafana
Provides dashboards for monitoring system performance.

### OpenTelemetry + Jaeger
Distributed tracing across services:

```
Gateway
   |
   +-- Auth Service
   |
   +-- Task Service
        |
        +-- PostgreSQL
```

## Rate Limiting

Implemented using Redis:

```
rate:<IP>:<PATH>
```

Uses atomic Redis operations:

```
INCR + ExpireNX
```

Returns:

```
HTTP 429 Too Many Requests
```

when limits are exceeded.

## Tech Stack

- **Language:** Go 1.22+
- **Database:** PostgreSQL 15
- **Cache:** Redis 7
- **Containerization:** Docker + Docker Compose
- **Monitoring:** Prometheus, Grafana
- **Tracing:** OpenTelemetry, Jaeger

## Running the Project

Start all services:

```bash
docker compose up -d --build
```

Check running containers:

```bash
docker compose ps
```

View logs:

```bash
docker compose logs -f <service>
```

## Project Structure

```
.
├── gateway/
├── auth-service/
├── task-service/
├── docker-compose.yml
├── prometheus/
└── grafana/
```