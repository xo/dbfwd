# D19. dbfwd gives the driver the CA of a TLS endpoint

Status: Proposed.

A forward ends at `127.0.0.1`, but the certificate of a TLS endpoint names
the Services of the cluster. So a driver that checks the certificate refuses
the connection. The drivers of `dbimp` v0.27.0 take three keys for this, by
its D238: `tls_ca`, `tls_server_name` and `tls_skip_verify`. Each one needs
`tls=true`.

1. `dbfwd` reads the CA (the certificate authority) and the certificate of a
   TLS endpoint from the Secrets where the operator keeps them. That covers a
   certificate the operator signs and one the person supplies, such as one
   from cert-manager. `docs/OPERATORS.md` names the Secrets of each operator.
2. `dbfwd` adds `tls_ca`, with the PEM text of the CA, and `tls_server_name`
   to the local URL. The server name is `<service>.<namespace>.svc` when the
   certificate holds it, and else a name that the certificate holds. The
   driver then checks the certificate in full, through the forward.
3. A certificate that a public CA signs has no CA in the Secret. `dbfwd` then
   adds `tls_server_name` alone, and the driver checks against the system
   roots.
4. `dbfwd` gives the PEM text and never writes a file. A file would need a
   name and a cleanup on `Close` and on a canceled `Resolve`. A CA is not a
   secret, and the local URL goes only to the caller (D10, D11). `dbfwd` reads
   only the keys `ca.crt` and `tls.crt`, never a private key.
5. A missing Secret, a missing key and a Secret that RBAC forbids all leave
   `tls=true` alone. The CA is an addition, so it never makes `Resolve` fail.
6. `dbfwd` never sets `tls_skip_verify`. A person who sets `tls_ca`,
   `tls_server_name` or `tls_skip_verify` in the URL chooses the check, and
   `dbfwd` adds neither key.
