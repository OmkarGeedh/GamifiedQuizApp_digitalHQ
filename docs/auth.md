# Authentication & Client Session Specification

This document provides the authoritative specification for authentication, user registration, token lifecycle, password management, and security mechanisms in the **Gamified Quiz App Backend**.

---

## 1. Architectural Overview

```mermaid
graph TD
    Client[Client Mobile / Web / Postman] -->|HTTP / JSON| API[Gin Backend Engine]
    
    subgraph Routing[Dual Prefix Routing Layer]
        R1[Root Group: /auth/...]
        R2[V1 Group: /api/v1/auth/...]
    end

    API --> Routing

    subgraph Security[Security & Validation]
        RateLimit[IP & Route Rate Limiters]
        Pepper[Bcrypt + PASSWORD_SECRET Pepper]
        JWTAuth[ClientAuthMiddleware / JTI Blacklist]
    end

    Routing --> Security

    subgraph State[State & Storage]
        Redis[(Redis 7 Cache<br/>Cooldowns, Blacklist, OTPs)]
        MemFallback[(sync.Map In-Memory Fallback<br/>Offline Resiliency)]
        PG[(PostgreSQL 18<br/>clients)]
    end

    Security --> Redis
    Redis -.->|Fallback if Redis down| MemFallback
    Security --> PG
```

### Key Architectural Tenets:
1. **Dual Route Registration**: Every auth route is registered twice—at the root (`/auth/...`) and under `/api/v1` (`/api/v1/auth/...`).
2. **Password Security**: Passwords are never stored in plaintext and never hashed with standard bcrypt alone. Passwords are salted and peppered: `bcrypt(password + PASSWORD_SECRET)`.
3. **Stateless JWTs with Secure Cookies**: Login and signup issue both a short-to-medium lived Access Token and a long-lived Refresh Token. Tokens are delivered both in the JSON response payload and via `HttpOnly`, `SameSite=Lax` secure cookies (`clientAccessToken`, `clientRefreshToken`).
4. **JTI Revocation & Redis Blacklisting**: On logout, the Access Token's unique `jti` (JWT ID) is blacklisted in Redis for the remaining duration of its TTL, preventing token reuse even before natural expiration.
5. **Running Without Redis**: If Redis is not configured, or not reachable when the server starts, sign-up cooldowns, limits and codes and pending password changes are kept in memory (per instance, lost on restart). Two protections are off: the per-IP request limit on `/auth` and the logout blacklist (point 4).

---

## 2. Token Lifecycle & Specifications

| Token Type | Claim Payload | Default Lifetime | Storage / Transmission |
| :--- | :--- | :--- | :--- |
| **Access Token** | `client_id`, `email`, `google`, `exp`, `jti` | 30 days (configurable via `JWT_ACCESS_TOKEN_EXPIRY_DAYS`) | Response JSON + `clientAccessToken` cookie + `Authorization: Bearer <token>` header |
| **Refresh Token** | `client_id`, `email`, `google`, `exp` | 180 days (configurable via `JWT_REFRESH_TOKEN_EXPIRY_DAYS`) | Response JSON + `clientRefreshToken` cookie + DB `clients.refresh_token` |

- Only access tokens have a `jti`, and only they open the API. A refresh token sent as `Bearer` gets a `401`: it can only be exchanged at `/auth/refresh`.
- `google` says whether the account was linked to Google when the token was issued (see [Google Sign-In](#4-google-sign-in)).

### WebSocket Token Authentication
WebSockets (`/ws/game` and `/api/v1/ws/game`) cannot send custom HTTP headers during the browser upgrade handshake. Clients authenticate by supplying the JWT Access Token in the query parameter:
```
ws://localhost:8080/ws/game?token=<access_token>
```

---

## 3. Endpoints & API Reference

All requests and responses use standard JSON with the response envelope:
```json
{
  "success": true,
  "message": "Operation description",
  "data": { ... },
  "errors": null,
  "timestamp": "2026-10-18T11:00:00Z"
}
```

### 3.1 Authentication (`/auth`)

#### 1. Login
- **Endpoint**: `POST /auth/login` (or `/api/v1/auth/login`)
- **Headers**: `Content-Type: application/json`
- **Request Body**:
  ```json
  {
    "email": "player@example.com",
    "password": "secretpassword123"
  }
  ```
- **Success Response (`200 OK`)**:
  ```json
  {
    "success": true,
    "message": "Client logged in successfully",
    "data": {
      "accessToken": "eyJhbGciOi...",
      "refreshToken": "eyJhbGciOi...",
      "tokenType": "Bearer",
      "expiresIn": 2592000,
      "client": {
        "id": 1,
        "username": "demo_player",
        "email": "player@example.com",
        "phone": "+1234567890",
        "status": "active"
      },
      "message": "Authentication successful."
    }
  }
  ```

#### 2. Refresh Token
- **Endpoint**: `POST /auth/refresh` (or `/api/v1/auth/refresh`)
- **Headers**: `Content-Type: application/json`
- **Request**: Sent via `clientRefreshToken` cookie automatically, or explicitly in the request body:
  ```json
  {
    "refreshToken": "eyJhbGciOi..."
  }
  ```
- **Success Response (`200 OK`)**:
  ```json
  {
    "success": true,
    "message": "Token refreshed successfully",
    "data": {
      "accessToken": "eyJhbGciOi...",
      "message": "Access token refreshed and updated in cookie."
    }
  }
  ```

#### 3. Logout
- **Endpoint**: `POST /auth/logout` (or `/api/v1/auth/logout`)
- **Authentication**: Required (`Bearer <access_token>` or `clientAccessToken` cookie)
- **Action**: Clears refresh token in PostgreSQL, blacklists the current JWT `jti` in Redis, and clears auth cookies.
- **Success Response (`200 OK`)**:
  ```json
  {
    "success": true,
    "message": "Client logged out successfully",
    "data": {
      "message": "Logged out successfully and cookies cleared."
    }
  }
  ```

#### 4. Google Sign-In
- **Endpoint**: `POST /auth/google` (or `/api/v1/auth/google`)
- **Request Body**: `{"idToken": "<Google ID token>"}`
- **Success Response**: As for login, with `201 Created` when the account is new.

One email is one account:

- **An account with the same email already exists**: Google opens that account, and from then on only Google does. Nobody checks the email of a password sign-up, so the password may belong to somebody else. Login with it gets a `401` ("Please continue with Google"), and sessions opened with it end within a minute. Tokens issued before the `google` claim existed stay valid until they expire.
- **The player's Google email has changed**: The account is found by its Google ID and takes over the new email, unless another account already has it.
- **Password sign-up with the email of a Google player**: `409`.

---

### 3.2 Registration & Signup Flow (`/auth/signup`)

There are two ways to sign up:

- `POST /auth/signup` creates the account at once and does **not** check the email address. The app uses this one.
- The two-step flow below asks for a code first. It is meant to confirm the address, but no email is sent yet. No app screen uses it.

```mermaid
sequenceDiagram
    autonumber
    actor Player as User / Client
    participant App as Backend API
    participant Cache as Redis / Memory
    participant DB as PostgreSQL

    Player->>App: POST /auth/signup/send-code (details, email, password)
    App->>DB: Check if email already registered
    App->>Cache: Enforce 60s cooldown & rate limit (max 5 / 15m)
    App->>Cache: Store PendingSignupData (TTL: 10m)
    App-->>Player: 200 OK { message: "Verification code sent to ..." }

    Note over Player,App: No email is sent yet. The code is in the server log and, outside production, in the response

    Player->>App: POST /auth/signup/verify (email, 6-digit OTP)
    App->>Cache: Fetch pending signup & verify OTP
    App->>DB: Insert the clients row (100 coins, 10 gems, level 1)
    App->>Cache: Invalidate pending signup key
    App->>App: Generate Access & Refresh Tokens
    App-->>Player: 201 Created { accessToken, refreshToken, client }
```

#### Step 1: Send Verification Code
- **Endpoint**: `POST /auth/signup/send-code`
- **Request Body**:
  ```json
  {
    "displayName": "new_player",
    "email": "new_player@example.com",
    "password": "securepassword123"
  }
  ```
- **Rate Limit & Cooldown**:
  - Max 5 verification requests per email per 15-minute window.
  - 60-second cooldown between resend requests.
- **Code**: 6 random digits, valid for 10 minutes. 5 wrong tries cancel it.

#### Resend Code
- **Endpoint**: `POST /auth/signup/resend-code`
- **Request Body**:
  ```json
  {
    "email": "new_player@example.com"
  }
  ```

#### Step 2: Verify & Create Account
- **Endpoint**: `POST /auth/signup/verify`
- **Request Body**:
  ```json
  {
    "email": "new_player@example.com",
    "otp": "<6-digit code>"
  }
  ```
- **Success Response (`201 Created`)**:
  Returns the created `client` profile and tokens, immediately authenticating the user.

---

### 3.3 Session Inspection (`/session`, `/verify-session`)

Authenticated routes requiring `Bearer <token>`:

- `GET /session` (or `/api/v1/session`): Returns current client profile details.
- `GET /verify-session` (or `/api/v1/verify-session`): Lightweight health-check returning `{"active": true, "status": "active"}`.

---

### 3.4 Change Password (Authenticated)

1. **Request Code**: `POST /change-password-request` with `{"oldPassword": "...", "newPassword": "..."}`. Checks the old password and keeps a hash of the new one, with a random 6-digit code, for 2 minutes. Accounts linked to Google have no password to change and get a `400`. The code is written to the server log; the response contains it (`otp`) only outside production.
2. **Verify Change**: `POST /change-password-verify` with `{"otp": "<6-digit code>"}`. Saves the new password hash and cancels the refresh token, so every device has to log in again when its access token expires. Each code works once. A wrong or expired code gets a `400`, and 5 wrong tries cancel it.
