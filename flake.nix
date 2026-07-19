{
  description = "Punchcard - A simple time tracking application";

  inputs.nixpkgs.url = "nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      lastModifiedDate = self.lastModifiedDate or self.lastModified or "19700101";
      version = builtins.substring 0 8 lastModifiedDate;
      supportedSystems = [
        "x86_64-linux"
        "x86_64-darwin"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forAllSystems = nixpkgs.lib.genAttrs supportedSystems;
      nixpkgsFor = forAllSystems (system: import nixpkgs { inherit system; });
    in
    {
      packages = forAllSystems (
        system:
        let
          pkgs = nixpkgsFor.${system};
        in
        rec {
          punchcard = pkgs.callPackage ./nix/package.nix { inherit version; };
          # Command line client only, for machines that just talk to a server.
          punch = punchcard.overrideAttrs (old: {
            pname = "punch";
            name = "punch-${version}";
            subPackages = [ "cmd/punch" ];
            meta = old.meta // {
              description = "Command line client for punchcard";
              mainProgram = "punch";
            };
          });
          default = punchcard;
        }
      );

      nixosModules = rec {
        punchcard = ./nix/module.nix;
        default = punchcard;
      };

      checks = forAllSystems (
        system:
        nixpkgs.lib.optionalAttrs (nixpkgs.lib.hasSuffix "-linux" system) {
          nixos-module = import ./nix/test.nix {
            pkgs = nixpkgsFor.${system};
            nixosModule = self.nixosModules.punchcard;
          };
        }
      );

      devShells = forAllSystems (
        system: with nixpkgsFor.${system}; {
          default = mkShell {
            buildInputs = [
              go
              gopls
              gotools
              sqlc
              sqlite
            ];
          };
        }
      );
    };
}
