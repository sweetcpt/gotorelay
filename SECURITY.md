# Security

Use the project maintainer's private contact channel for credential exposures and vulnerabilities. On GitHub, use **Security → Report a vulnerability** when private reporting is enabled. Include the affected component and version, impact, and redacted evidence. Keep authentication values, cookies, and live data out of issues and attachments.

Keep the Go API and operations UI on loopback unless you configure an authenticated access boundary. Use separate values for the Telegram Bot token and the application's HTTP API token. Store credentials in files with restricted ownership and permissions. Limit source discovery to its configured owner.

If a credential enters Git, revoke or rotate it with the provider. Check deployed configurations, copies, and to-be-published refs. Keep the replacement credential out of command arguments and build logs. If you roll back an application, retain the replacement credential. Follow [GitHub guidance on sensitive data](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/removing-sensitive-data-from-a-repository) before sharing affected history.
