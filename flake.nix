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
          voice = pkgs.runCommand "mimori-voice" {
            nativeBuildInputs = [ pkgs.swift ];
            buildInputs = [ pkgs.apple-sdk_26 ];
          } ''
            export HOME="$TMPDIR"
            # Nix supplies Swift's system library stubs separately from the SDK.
            swiftc -O -target arm64-apple-macosx26.0 -L${pkgs.swift}/lib ${./voice}/main.swift -o "$out" \
              -Xlinker -sectcreate -Xlinker __TEXT -Xlinker __info_plist -Xlinker ${./voice}/Info.plist
          '';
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
              cp -R node_modules bedrock.js bridge.js models.js package.json "$out/"
            '';
          };
          runtime = pkgs.buildGoModule {
            pname = "mimori-goda";
            version = "2.0.0-dev";
            src = self;
            vendorHash = "sha256-fVb7AGbi3DLDGLXHEwJDNglA1ctQVVSOx/FdUCDbCSk=";
            subPackages = [ "cmd/mimori-goda" "cmd/mimori" ];
            passthru.hasWork = true;
            meta.mainProgram = "mimori-goda";
            ldflags = [
              "-X github.com/ttak0422/mimori/v2/internal/runtime.node=${node}/bin/node"
              "-X github.com/ttak0422/mimori/v2/internal/runtime.bridge=${claude}/bridge.js"
            ];
            checkPhase = "go test ./...";
          };
        in {
          inherit claude;
          neovim = pkgs.runCommand "mimori-nvim" {
            passthru.hasToggle = true;
            passthru.hasPanel = true;
            passthru.hasVoice = true;
            passthru.hasContext = true;
          } ''
            mkdir -p "$out"
            cp -R ${./lua} "$out/lua"
            ${pkgs.lib.optionalString pkgs.stdenv.hostPlatform.isDarwin ''
              mkdir -p "$out/libexec"
              ln -s ${voice} "$out/libexec/mimori-voice"
            ''}
          '';
          default = runtime;
          # Keep existing build commands working without selecting a harness.
          personal = runtime;
          business = runtime;
        });
      checks = eachSystem (system:
        let
          pkgs = import nixpkgs { inherit system; };
          packages = self.packages.${system};
          goda = pkgs.fetchFromGitHub {
            owner = "Shougo";
            repo = "goda.vim";
            rev = "dbaf180e128608146ab0e4176860b5f7ed15a90e";
            hash = "sha256-O/DGGOWdCVQSFoZ2KH0WYALdYpQ3AUvuwv+UoRkx4Zw=";
          };
        in {
          inherit (packages) default;
          editor = pkgs.runCommand "mimori-editor-tests" {
            nativeBuildInputs = [ pkgs.python3 pkgs.neovim-unwrapped pkgs.git ];
          } ''
            nvim -u NONE -i NONE -n --headless -l ${./tests/editor.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/panel.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/reply_history.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/changes.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/workflow.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/context.lua} ${packages.neovim} ${packages.default}/bin/mimori
            nvim -u NONE -i NONE -n --headless -l ${./tests/completion.lua} ${packages.neovim}
            nvim -u NONE -i NONE -n --headless -l ${./tests/voice.lua} ${packages.neovim}
            python3 ${./tests/e2e}/run.py ${packages.default}/bin/mimori-goda ${goda} ${packages.neovim} \
              --with-claude --work-cli ${packages.default}/bin/mimori
            touch "$out"
          '';
        });
    };
}
