class Q0 < Formula
  desc "Query local logs with SQLite and track changes across reads"
  homepage "https://github.com/cahlchang/q0"
  url "https://github.com/cahlchang/q0/archive/refs/tags/v2.1.1.tar.gz"
  sha256 "26df828806aa171fd257329319f39af5535d404df77464783f6ff98f513832f6"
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
