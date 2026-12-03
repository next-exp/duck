# DUCK API authentication

The API configuration setting `auth_enabled` defaults to `false`. In that mode the existing DAQ controls remain accessible, and the frontend opens directly to data taking. With `auth_enabled: true`, the API checks a bearer token on every DUCK and run-lifecycle RPC and on `/metrics`. Both health checks and authentication discovery remain public.

## Enable authentication

1. For an existing DUCK database, apply `database/migrations/20261201_token_auth.sql` followed by `database/migrations/20261202_auth_user_revisions.sql`. If upgrading an earlier authentication-enabled build, stop the old API controllers before running the revision migration and start the updated controllers together. Fresh installations using `database/schema.sql` include both migrations.
2. On the API host, create the first administrator using the installed API executable and its usual YAML configuration. The command reads the password from standard input and exits. Supply a protected password file or pipe from a password manager.

   ```sh
   duckAPI -config /etc/duck/configuration.yml -bootstrap-admin daq-admin < /run/secrets/duck-initial-password
   ```

3. Configure the public frontend and API for HTTPS. For Centrifugo v5, enable `allow_subscribe_for_client`, `allow_subscribe_for_anonymous` and `allow_publish_for_client`. Keep `client_anonymous`, `client_insecure`, `allow_publish_for_anonymous`, `allow_publish_for_subscriber` and `api_insecure` disabled. Use a private random signing key shared by DUCK and Centrifugo. When upgrading an existing deployment, rotate this key on the broker and workers to retire previously issued, non-expiring browser credentials. Restrict broker management, direct worker RPCs and the database to trusted backend hosts.
4. Set `auth_enabled: true` in the API YAML and restart the API. Open the frontend, sign in, and go to **Users**. An enabled API checks that the authentication schema and an active user administrator exist before it serves requests.

## Assign roles

| Role | Access |
| --- | --- |
| `read` | Monitoring, inventory, current and historical run state, statistics, logs and metrics. Every account receives this role. |
| `run_control` | Start, Stop, preparation, claim, abort, restart and test-device control. |
| `configuration` | Manage GDCs, LDCs, equipment, decoder and TOPI settings, including reads involving credentials. |
| `user_admin` | Create, edit, disable and delete accounts, reset passwords, issue and revoke service credentials. |

Assign the three additional roles independently. The bootstrap administrator initially has all four. An enabled interactive user administrator must always remain. New passwords must be 6 to 63 Unicode characters long and are hashed with bcrypt. Existing passwords continue to work. Password resets and account disabling revoke existing credentials. Changes to an account’s roles take effect on the next API call. To edit or delete an account, send the revision returned by `ListUsers` or the last successful `SaveUser`. A stale revision yields `aborted`. The Users page reloads the committed permissions for review.

## Browser sessions

The GUI calls `/daq/apiService.Auth/GetAuthStatus` before mounting protected views. Login returns a 15-minute bearer access token and a single-use refresh token. The frontend keeps the access token in memory and the refresh token in tab-scoped session storage. A Web Lock gives each signed-in tab exclusive use of its session. Reloading that tab exchanges its refresh token for a new pair and loads current permissions. A duplicated tab prompts for its own sign-in. In browsers without Web Locks, the tab keeps its credentials in memory and prompts again on reload. Concurrent requests in one tab share a refresh. Sessions have an absolute seven-day lifetime. Sign-out clears credentials from the tab immediately and asks the API to revoke the pair. A notice appears if server revocation could not be confirmed.

API clients can POST Connect JSON to `/daq/apiService.Auth/Login` with `username` and `password`, send `Authorization: Bearer <accessToken>` on protected calls, then POST `{"refreshToken":"<refreshToken>"}` to `Refresh` or `Logout`. Store both replacement tokens after each refresh. An unauthenticated response indicates a missing, expired or revoked credential. A permission-denied response indicates a role restriction.

The existing `DuckAPI/GetToken` method supplies a separate five-minute, signed, read-only Centrifugo connection token when authentication is enabled. Clients obtain a fresh message token through the authenticated DUCK API. Centrifugo enforces that token’s expiry independently.

## FPGA and other services

In **Users**, create a service account, assign its roles and issue a named token. Set the lifetime in days, from 1 to 36,525. Copy the bearer token at issuance. DUCK stores only its SHA-256 digest and expiry. Service accounts use these tokens for API calls, including `GetToken` for telemetry, and have no password login or user-admin role.

For NEXT-DAQ, give the service account `run_control` for coordinated runs and add `configuration` if FPGA operators should edit DUCK configuration. In the FPGA web app, save the token and its API origin in **DUCK integration**. To rotate it, issue another token, update the controller and then revoke the old token in **Users**. The account’s roles govern all its tokens.
