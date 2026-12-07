# Fylvo Desktop for NixOS (desktop/LINUX.md, "NixOS"). The package is built against the nixpkgs
# pinned in flake.lock, so an update of the system's nixpkgs does not build it again; the build
# of each release is in the binary cache below.
{
  description = "Fylvo Desktop: your own Fylvo server as a drive or synced folders";

  nixConfig = {
    extra-substituters = [ "https://fylvo.cachix.org" ];
    extra-trusted-public-keys = [ "fylvo.cachix.org-1:CACHIX_PUBLIC_KEY" ];
  };

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";

  outputs =
    { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      forSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forSystems (pkgs: rec {
        fylvo-desktop = pkgs.callPackage ./desktop/nix/package.nix { };
        default = fylvo-desktop;
      });
    };
}
