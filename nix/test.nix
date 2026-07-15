{ pkgs, nixosModule }:
let
  issuer = "http://localhost:9000";

  # Minimal OIDC discovery document so punchcard can initialize its provider
  # without a real identity provider.
  oidcDiscovery = pkgs.writeTextDir "/.well-known/openid-configuration" (
    builtins.toJSON {
      inherit issuer;
      authorization_endpoint = "${issuer}/authorize";
      token_endpoint = "${issuer}/token";
      jwks_uri = "${issuer}/jwks";
      response_types_supported = [ "code" ];
      subject_types_supported = [ "public" ];
      id_token_signing_alg_values_supported = [ "RS256" ];
    }
  );
in
pkgs.testers.runNixOSTest {
  name = "punchcard";

  nodes.machine = {
    imports = [ nixosModule ];

    services.punchcard = {
      enable = true;
      database.type = "postgresql";
      oidc = {
        issuerUrl = issuer;
        clientId = "punchcard";
        redirectUrl = "http://localhost:8080/callback";
      };
      environmentFile = pkgs.writeText "punchcard-test-env" "OIDC_CLIENT_SECRET=test-secret";
    };

    systemd.services.fake-oidc = {
      wantedBy = [ "multi-user.target" ];
      serviceConfig = {
        ExecStart = "${pkgs.python3}/bin/python3 -m http.server 9000 --directory ${oidcDiscovery}";
        DynamicUser = true;
      };
    };

    systemd.services.punchcard = {
      after = [ "fake-oidc.service" ];
      wants = [ "fake-oidc.service" ];
    };
  };

  testScript = ''
    machine.wait_for_unit("fake-oidc.service")
    machine.wait_for_open_port(9000)
    machine.wait_for_unit("punchcard.service")
    machine.wait_for_open_port(8080)

    machine.succeed("curl -sSf http://localhost:8080/login | grep -i login")

    # Schema was applied to PostgreSQL.
    machine.succeed("sudo -u postgres psql -d punchcard -c '\\dt' | grep time_entries")
  '';
}
