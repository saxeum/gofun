</$objtype/mkfile

# gofun - common repository tasks.  Run: mk [target]
# The first rule is the default target, so `mk` alone prints help.
#
# Notes on 9front's git, learned the hard way:
#  * git/add, git/walk, git/log and git/commit need a *running* git/fs;
#    without one they fail with "no running git/fs".  Each recipe below
#    sources the standard git rc library and calls gitup, which starts
#    git/fs idempotently (only if .git/fs/ctl is absent).  Recipes must do
#    this themselves because every orchat run_rc call is a fresh `rc -c`
#    with no surviving background process.
#  * git/commit needs an explicit path argument; with none it dies with
#    "nothing to commit" even when files are staged, so commit passes ".".
#  * In rc, `=` is a metacharacter, so a bare M=message is a syntax error.
#    Quote it:  mk commit 'M=initial import'.

help:VQ:
	echo 'gofun'
	echo ''
	echo 'usage: mk [target]'
	echo ''
	echo '  help      this message'
	echo '  status    working tree status (tracked + untracked)'
	echo '  diff      diff working tree against HEAD'
	echo '  log       recent history, 10 commits'
	echo '  add       stage everything under the repo root'
	echo '  remove    unstage a path; pass P'
	echo '  commit    commit the working tree; pass M'
	echo '  branch    list all branches'
	echo '  query     resolve a revision; pass Q'
	echo '  guard     scan the tree for credentials (run before add)'
	echo '  clean     remove transient files'
	echo ''
	echo 'examples (quote the assignment: = is an rc metacharacter):'
	echo "  mk add"
	echo "  mk commit 'M=initial import'"
	echo "  mk query 'Q=heads/front'"

status:VQ:
	. /sys/lib/git/common.rc
	gitup
	git/walk -f TU

diff:VQ:
	. /sys/lib/git/common.rc
	gitup
	git/diff

log:VQ:
	. /sys/lib/git/common.rc
	gitup
	git/log -s -n 10

add:VQ:
	. /sys/lib/git/common.rc
	gitup
	./secretcheck.rc . || exit 'secret scan failed; not staging'
	git/add .

remove:VQ:
	. /sys/lib/git/common.rc
	gitup
	if(~ $#P 0){
		echo "usage: mk remove 'P=path'"
		exit 'missing path'
	}
	git/add -r $P

commit:VQ:
	. /sys/lib/git/common.rc
	gitup
	if(~ $#M 0){
		echo "usage: mk commit 'M=message'"
		exit 'missing message'
	}
	git/commit -m $"M .

branch:VQ:
	. /sys/lib/git/common.rc
	gitup
	git/branch -a

query:VQ:
	. /sys/lib/git/common.rc
	gitup
	if(~ $#Q 0){
		echo "usage: mk query 'Q=revision'"
		exit 'missing revision'
	}
	git/query $Q

guard:VQ:
	./secretcheck.rc .

clean:VQ:
	rm -f *.[$OS] [$OS].* *~ ,* *.tmp
