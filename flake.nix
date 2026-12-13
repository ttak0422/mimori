{
  description = "Mimori managed sessions for goda.vim";
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  outputs = { self, nixpkgs }:
    let
      eachSystem = nixpkgs.lib.genAttrs [ "aarch64-darwin" "x86_64-linux" "aarch64-linux" ];
    in {
      packages = eachSystem (system:
        let
          pkgs = import nixpkgs { inherit system; };
          node = pkgs.nodejs_24;
          claude = pkgs.buildNpmPackage {
            pname = "mimori-claude";
            version = "0.3.346";
            src = ./providers/claude;
            nodejs = node;
            npmDepsHash = "sha256-UE0mb0irxcm0uS7srFiDK+SODV6ryQeOsrbvTVdtq3w=";
            npmFlags = [ "--ignore-scripts" ];
            dontNpmBuild = true;
            installPhase = ''
              mkdir -p "$out"
              cp -R node_modules bedrock.js bridge.js package.json "$out/"
            '';
          };
          mkRuntime = withClaude: pkgs.buildGoModule {
            pname = "mimori-goda";
            version = "2.0.0-dev";
            src = self;
            vendorHash = "sha256-Vsak5NCcsSBGb1aMArlwPrNR3QKN7XW7p6yyayQ0mh4=";
            subPackages = [ "cmd/mimori-goda" ];
            ldflags = pkgs.lib.optionals withClaude [
              "-X github.com/ttak0422/mimori/v2/internal/runtime.node=${node}/bin/node"
              "-X github.com/ttak0422/mimori/v2/internal/runtime.bridge=${claude}/bridge.js"
            ];
            checkPhase = "go test ./...";
          };
        in {
          inherit claude;
          default = mkRuntime false;
          business = mkRuntime true;
        });
      checks = eachSystem (system: { inherit (self.packages.${system}) default business; });
    };
}
