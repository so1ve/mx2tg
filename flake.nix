{
  description = "Personal Matrix to Telegram Forum Topics bidirectional bridge";

  nixConfig = {
    extra-substituters = [ "https://cache.so1ve.dev" ];
    extra-trusted-public-keys = [
      "cache.so1ve.dev-1:SijyzF9iE/VZwMXgMpd/HrNX9iItDZ1tdiNdeGakQGY="
    ];
  };

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forAllSystems = nixpkgs.lib.genAttrs systems;
      mkPackage =
        pkgs:
        pkgs.buildGoModule {
          pname = "mx2tg";
          version = "0.1.0";

          src = pkgs.lib.fileset.toSource {
            root = ./.;
            fileset = pkgs.lib.fileset.unions [
              ./go.mod
              ./go.sum
              ./cmd
              ./internal
            ];
          };

          vendorHash = "sha256-ByKtoznB5EBfI8zjrlweXc6yEwWwrsWyA1Tlz0JTMxc=";
          subPackages = [ "cmd/mx2tg" ];
          tags = [ "goolm" ];
          env.CGO_ENABLED = 0;
          ldflags = [
            "-s"
            "-w"
          ];

          nativeBuildInputs = [ pkgs.makeWrapper ];
          postInstall = ''
            wrapProgram "$out/bin/mx2tg" \
              --prefix PATH : "${
                pkgs.lib.makeBinPath [
                  pkgs.ffmpeg-headless
                  pkgs.lottieconverter
                ]
              }"
          '';

          meta = {
            description = "Personal Matrix to Telegram Forum Topics bidirectional bridge";
            license = pkgs.lib.licenses.mit;
            mainProgram = "mx2tg";
          };
        };
    in
    {
      packages = forAllSystems (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
        in
        {
          default = mkPackage pkgs;
          mx2tg = mkPackage pkgs;
        }
      );

      devShells = forAllSystems (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
        in
        {
          default = pkgs.mkShell {
            packages = [
              pkgs.ffmpeg-headless
              pkgs.go
              pkgs.gopls
              pkgs.lottieconverter
            ];
            env.CGO_ENABLED = 0;
          };
        }
      );
    };
}
