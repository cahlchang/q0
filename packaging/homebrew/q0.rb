class Q0 < Formula
  desc "Query local logs with SQLite and track changes across reads"
  homepage "https://github.com/cahlchang/q0"
  url "https://github.com/cahlchang/q0/archive/refs/tags/v2.2.0.tar.gz"
  sha256 "1779d74ef653554d71064cf4cded3998b6960cb14d5a299227656a4d081cc0a7"
  license "MIT"

  depends_on "go" => :build
  depends_on "llama.cpp"

  deny_network_access!

  def fetch
    system "go", "mod", "download"
  end

  def install
    ldflags = "-X main.runtimeDir=#{Formula["llama.cpp"].opt_bin}"
    system "go", "build", *std_go_args(ldflags:)
  end

  test do
    (testpath/"events.log").write "INFO start\nERROR timeout\nINFO done\n"
    assert_equal version.to_s, shell_output("#{bin}/q0 version").strip
    assert_equal "1", shell_output("#{bin}/q0 -c ERROR events.log").strip
    assert_match "ERROR timeout", shell_output("#{bin}/q0 -session test -r 1:2 events.log")
    assert_equal "seen 2\n3:INFO done", shell_output("#{bin}/q0 -session test -r 2:3 events.log").strip
  end
end
