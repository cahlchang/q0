class Q0 < Formula
  desc "Query log files with SQLite and summarize changes locally"
  homepage "https://github.com/cahlchang/q0"
  version "1.3.0"
  license "MIT"

  on_macos do
    on_arm do
      url "https://github.com/cahlchang/q0/releases/download/v1.3.0/q0-darwin-arm64.tar.gz"
      sha256 "41d13d9b19d91c05a622e58f25c767652997e9fa50d5388c095f4d30cfbbfaa0"
    end
    on_intel do
      url "https://github.com/cahlchang/q0/releases/download/v1.3.0/q0-darwin-amd64.tar.gz"
      sha256 "ccf3fe2bea1a8d2b072684403e7f8f45f4ca18c95f1c138a13142c3244699453"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/cahlchang/q0/releases/download/v1.3.0/q0-linux-arm64.tar.gz"
      sha256 "c49160e17ed4bf8b64df6c571815dbcdf28a4f59cf664826a4437842c266e268"
    end
    on_intel do
      url "https://github.com/cahlchang/q0/releases/download/v1.3.0/q0-linux-amd64.tar.gz"
      sha256 "408b02ffa01e25d026139ee1ffaca46cb4baab92d5de3c21d91cefbbe4e51d9b"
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
    assert_equal "[1]", shell_output("#{bin}/q0 -c ERROR events.log").strip
    assert_predicate libexec/"q0-runtime/llama-completion", :executable?
  end
end
