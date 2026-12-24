class Q0 < Formula
  desc "Query log files with SQLite and summarize changes locally"
  homepage "https://github.com/cahlchang/q0"
  version "2.0.0"
  license "MIT"

  on_macos do
    on_arm do
      url "https://github.com/cahlchang/q0/releases/download/v2.0.0/q0-darwin-arm64.tar.gz"
      sha256 "f75ed6058b4b8339aa4c3bebc21a3d89b85278923bc3dcc3b8e5419798b6f525"
    end
    on_intel do
      url "https://github.com/cahlchang/q0/releases/download/v2.0.0/q0-darwin-amd64.tar.gz"
      sha256 "4d33cf7ab351070bf2ec801a16403180d27ca2e6d295351ef4fef7ffa6b6559c"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/cahlchang/q0/releases/download/v2.0.0/q0-linux-arm64.tar.gz"
      sha256 "8226ad973e724c614889c24314fbf4a9be4433cb622a7540b7efeeefda72a548"
    end
    on_intel do
      url "https://github.com/cahlchang/q0/releases/download/v2.0.0/q0-linux-amd64.tar.gz"
      sha256 "ab734043ff47b9d141f6c606dfd4155b330f00fe09a6fac19cf7b071126a9fa0"
    end
  end

  def install
    libexec.install "q0", "q0-runtime"
    bin.install_symlink libexec/"q0"
    doc.install "THIRD_PARTY.txt"
  end

  test do
    assert_equal version.to_s, shell_output("#{bin}/q0 version").strip
    (testpath/"events.log").write "INFO start\nERROR timeout\n"
    assert_equal "1", shell_output("#{bin}/q0 -c ERROR events.log").strip
    assert_predicate libexec/"q0-runtime/llama-completion", :executable?
  end
end
