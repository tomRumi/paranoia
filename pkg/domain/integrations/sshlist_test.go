package integrations

import (
	"strings"
	"testing"
)

func TestMatchCommand(t *testing.T) {
	list := []string{
		"uptime",
		"tail -n {number} {file under /var/log}",
		"systemctl status {one of nginx, postgresql}",
		"grep {text} {file under /var/log}",
		"mysql -e {database query} shop",
		"echo {text}",
	}
	for _, c := range []struct{ cmd, want string }{
		{"uptime", `'uptime'`},
		{`tail -n 20 /var/log/nginx/error.log`, `'tail' '-n' '20' '/var/log/nginx/error.log'`},
		{`systemctl  status "nginx"`, `'systemctl' 'status' 'nginx'`},
		{`grep 'a; rm -rf /' /var/log/syslog`, `'grep' 'a; rm -rf /' '/var/log/syslog'`},
		{`mysql -e "select * from t where a = 'x';" shop`, `'mysql' '-e' 'select * from t where a = '\''x'\'';' 'shop'`},
		{`mysql -e 'Show tables' shop`, `'mysql' '-e' 'Show tables' 'shop'`},
		{`echo ''`, `'echo' ''`},
		{`echo a\ b`, `'echo' 'a b'`},
		{`echo "a\b \" \\"`, `'echo' 'a\b " \'`},
		{`echo '$(id)'`, `'echo' '$(id)'`},
	} {
		got, err := MatchCommand(list, c.cmd)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.cmd, got, err, c.want)
		}
	}
	for _, c := range []struct{ cmd, why string }{
		{"uptime; id", "semicolon"}, {"uptime | sh", "pipe"}, {"uptime && id", "an &"}, {"echo $(id)", "$ outside"}, {"echo `id`", "backtick"},
		{`echo "$(id)"`, "inside double quotes"}, {"echo \"`id`\"", "inside double quotes"}, {`echo "\$x"`, "inside double quotes"}, {"uptime\nid", "line break"},
		{"echo a\x00b", "control"}, {"uptime > /etc/x", "redirect"}, {"uptime < x", "redirect"}, {"echo *", "wildcard"}, {"echo ~", "~"},
		{"echo 'a", "not closed"}, {`echo a\`, "backslash"}, {"", "empty"}, {"uptime -p", "takes 0 arguments"}, {"id", "no allowed command"},
		{"tail -n 20 -f /var/log/x", "argument 3"}, {"tail -n x /var/log/x", "digits"}, {"tail -n ٣ /var/log/x", "digits"}, {"tail -n 1 /etc/shadow", "under /var/log"},
		{"tail -n 1 /var/log/../../etc/shadow", ".."}, {"tail -n 1 /var/log", "under /var/log"}, {"tail -n 1 /var/log/.", "under /var/log"}, {"tail -n 1 /var/logs/x", "under /var/log"},
		{"systemctl status ssh", "one of"}, {"echo -n", "begin with -"}, {`mysql -e 'delete from t' shop`, "beginning SELECT"}, {`mysql -e 'selection' shop`, "beginning SELECT"},
		{`mysql -e 'system id' shop`, "beginning SELECT"}, {`mysql -e 'source /tmp/x' shop`, "beginning SELECT"}, {`mysql -e 'select 1 \! id' shop`, "backslash"},
		{`mysql -e 'select 1; drop table t' shop`, "one query"}, {`mysql -e 'select 1;;' shop`, "one query"},
	} {
		if got, err := MatchCommand(list, c.cmd); err == nil || got != "" || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%q: got %q, %v; want a refusal with %q", c.cmd, got, err, c.why)
		}
	}
	if _, err := MatchCommand(nil, "uptime"); err == nil {
		t.Error("an empty list allowed a command")
	}
}

func TestCheckCommandList(t *testing.T) {
	if err := CheckCommandList(CommandLines("uptime\n\n  tail -n {number} {file under /var/log/}  \ncat {file under /}\n")); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"", "ps | grep x", "cat /x > /y", "echo $HOME", "echo 'a'", `echo "a"`, `echo a\b`, "a; b", "a && b", "echo `id`", "FOO=1 uptime", "{text}", "{number} x",
		"echo {anything}", "echo {text}x", "echo x{text}", "echo {text", "echo a}", "docker inspect --format={{.Name}}", "cat {file under var}", "cat {file under /a/../b}",
		"echo {one of }", "echo {one of a,,b}", "echo\x01"} {
		if err := CheckCommandList(CommandLines(l)); err == nil {
			t.Errorf("%q was accepted", l)
		}
	}
}

func TestIsBuiltinSSH(t *testing.T) {
	if !IsBuiltinSSH(BuiltinSSH) || !IsBuiltinSSH(BuiltinSSHListed) || IsBuiltinSSH("https://x") {
		t.Fatal("IsBuiltinSSH")
	}
}
