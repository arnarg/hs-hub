{
  description = "Publishes services announced by tailnet nodes as Headscale extra DNS records";

  inputs.nixpkgs.url = "github:nixos/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAllSystems (pkgs: rec {
        hs-hub = pkgs.callPackage ./nix/package.nix { };
        default = hs-hub;
      });

      # Both modules share one package, which holds both binaries.
      nixosModules =
        let
          withPackage =
            module: services:
            { pkgs, ... }:
            {
              imports = [ module ];
              services = nixpkgs.lib.genAttrs services (_: {
                package = nixpkgs.lib.mkDefault self.packages.${pkgs.stdenv.hostPlatform.system}.hs-hub;
              });
            };
        in
        {
          hs-hub = withPackage ./nix/hs-hub.nix [ "hs-hub" ];
          hs-prom-sd = withPackage ./nix/hs-prom-sd.nix [ "hs-prom-sd" ];
          default = withPackage ./nix/module.nix [
            "hs-hub"
            "hs-prom-sd"
          ];
        };

      checks = forAllSystems (pkgs: {
        inherit (self.packages.${pkgs.stdenv.hostPlatform.system}) hs-hub;
      });

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gopls
            gcc # for `go test -race`
          ];
        };
      });

      formatter = forAllSystems (pkgs: pkgs.nixfmt);
    };
}
