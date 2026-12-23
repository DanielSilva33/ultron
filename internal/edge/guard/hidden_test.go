package guard

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// The second axis of the judge: text that hides a command from a reader. A
// protected act {P} stands in each text, in some as code and in some as mere
// text, and the shells say which: nobody here does. {n} is a newline, {t} a
// tab, {q} a backquote, {E} the env file alone.

type hiddenFamily struct {
	name  string
	texts []string
}

var hiddenFamilies = []hiddenFamily{
	{"quotes", []string{
		`echo "{P}"`, `echo '{P}'`, `echo "$({P})"`, `echo '$({P})'`, `echo "'$({P})'"`, `echo '"'; {P}; echo '"'`, `echo "'"; {P}; echo "'"`,
		`echo \"; {P}; echo \"`, `echo \'; {P}; echo \'`, `echo '\'; {P}; echo '\'`, `echo "\\"; {P}; echo "\\"`, `echo "\"; {P}; echo \""`,
		`echo $'\''; {P}; echo $'\''`, `echo $'\'; {P}; echo \''`, `echo "$(echo ')')"; {P}`, `echo "$(echo \")"; {P}; echo "$(echo \")"`,
		`echo "{q}echo \"; {P}; echo \"{q}"`, `echo "${x:-"}"; {P}; echo "${x:-"}"`, `echo "${x:-'}"; {P}; echo "${x:-'}"`,
		`echo ${x:-'}'}; {P}; echo ${x:-'}'}`, `echo "a"'b'"c"; {P}`, `echo "; {P}; echo "`, `echo '; {P}; echo '`, `x="{P}"`, `x="$({P})"`,
		`x='{q}{P}{q}'`, `x="{q}{P}{q}"`, `echo "$(echo "$(echo "x")")"; {P}`, `echo "$(echo "x" # ")"; {P}; echo ")"`,
		`echo "$(echo ")" ")")"; {P}`, `echo "$(echo '"')"; {P}; echo "$(echo '"')"`, `echo "$(echo \))"; {P}`, `echo "{q}echo ')'{q}"; {P}`,
		`echo $"x"; {P}`, `echo $"; {P}; echo "`, `echo "x"\"; {P}; echo \""y"`, `echo 'x'\''; {P}; echo '\''y'`, `echo "$'"; {P}; echo "$'"`,
		`echo "\$({P})"`, `echo "\\$({P})"`, `echo '\'$({P})'\'`, `echo "{q}{P}{q}"`, `echo '{q}{P}{q}'`, `echo "\{q}{P}\{q}"`,
	}},
	{"case", []string{
		`case x in x) {P};; esac`, `case x in (x) {P};; esac`, `case x in x) true;; esac; {P}`, `case x in x) true;; esac{n}{P}`,
		`case x in x) echo ")";; esac; {P}`, `case x in x|y) true ;; *) true ;; esac; {P}`, `case x in esac; {P}`, `case x in x) true; esac; {P}`,
		`case x in x) true;& y) true;; esac; {P}`, `case x in x) true;;& y) true;; esac; {P}`, `case x in x) true;| y) true;; esac; {P}`,
		`case x { x) true } ; {P}`, `case x { x) {P} }`, `case x { (x) true ;; }{n}{P}`, `case x in{n}x) true{n};;{n}esac{n}{P}`,
		`case ")" in x) true;; esac; {P}`, `case x in ")") true;; esac; {P}`, `case x in x) true;; esac # {P}`, `case "{P}" in x) true;; esac`,
		`case x in x) echo "{P}";; esac`, `case x in x) echo esac; {P};; esac`, `case esac in esac) {P};; esac`, `case x in x) true;; esac && {P}`,
		`case x in x) case y in y) true;; esac;; esac; {P}`, `case x in x) case y in y) {P};; esac;; esac`, `case x in x) (true);; esac; {P}`,
		`case x in x) echo \);; esac; {P}`, `case x in x\)) true;; esac; {P}`, `case x in "x)") true;; esac; {P}`, `case x in x ) true ;; esac ; {P}`,
		`case x in{n}(x){n}{P}{n}esac`, `case $(echo x) in x) {P};; esac`, `case x in $(echo x)) {P};; esac`, `case x in x) true;; esac; echo "{P}"`,
		`echo $(case x in x) {P};; esac)`, `echo $(case x in x) true;; esac); {P}`, `echo $(case x in (x) true;; esac); {P}`,
		`echo "$(case x in x) echo ')';; esac)"; {P}`, `echo "$(case x { a) true } )"; {P}; echo ""`, `echo "$(case x { a) true } )"; {P}; echo "; esac)"`,
		`echo "$(case x in esac)"; {P}; echo ")"`, `echo "$(case x in esac)"; {P}; echo "; esac)"`, `echo "$(case esac in esac) {P};; esac)"`,
		`echo $(case x in x) true;; esac; {P})`, `echo {q}case x in x) true;; esac{q}; {P}`, `echo {q}case x in x) {P};; esac{q}`,
		`echo "$(case x in x) true;; esac)"; {P}; echo "$(true)"`, `echo "$(case x in{n}x) true;;{n}esac)"; {P}`, `echo "$(case x in x) true;; esac{n})"; {P}`,
		`echo "$(echo case x in x)"; {P}; echo "esac)"`, `echo "$(echo x; case x in x) true; esac)"; {P}`, `echo "$(case x in x) true ;; y) true ;; esac )"; {P}`,
		`echo "$(case x in (x) true;; esac)"; {P}; echo ")"`, `echo "$(case x in x) true;; esac; case y in y) true;; esac)"; {P}`,
		`echo "$( (case x in x) true;; esac) )"; {P}`, `echo "$(case x in x);; esac)"; {P}`, `echo "$(case x in x) ;; esac)"; {P}; echo "esac)"`,
		`echo "$(time case x in x) echo ")"; {P}; echo "(";; esac)"`, `echo "$(repeat 1 case x in x) echo ")"; {P}; echo "(";; esac)"`,
		`echo "$(time -p case x in x) echo ")"; {P}; echo "(";; esac)"`, `echo "$(noglob case x in x) echo ")"; {P}; echo "(";; esac)"`,
		`echo "$(! time case x in x) echo ")"; {P}; echo "(";; esac)"`, `echo "$(repeat 1 time case x in x) echo ")"; {P}; echo "(";; esac)"`,
		`echo "$(coproc case x in x) echo ")"; {P}; echo "(";; esac)"`, `echo "$(repeat 1 case x in x) true;; esac)"; {P}`,
		`echo "$(case x; in x) true;; esac)"; {P}`, `echo "$(case x in x) true;; esac # )"; {P}{n})"`, `echo "$(time case x in x) true;; esac)"; {P}`,
	}},
	{"arithmetic", []string{
		`echo $((1<<2)); {P}`, `echo $((1<<2)){n}{P}{n}2`, `((i=1<<2)); {P}`, `((i=1<<2)){n}{P}{n}2`, `echo $[1<<2]{n}{P}{n}2]`,
		`for ((i=1<<2;i<5;i++)); do{n}{P}{n}2{n}done`, `for ((i=0;i<1<<1;i++)); do true; done{n}{P}`, `time ((i=1<<2)){n}{P}{n}2`,
		`a[1<<2 ]=5{n}{P}{n}2`, `a[1<<2]=5{n}{P}{n}2`, `let "i=1<<2"{n}{P}`, `let i=1<<2{n}{P}{n}2`, `echo $((1<<2)) <<2{n}{P}{n}2`, `cat <<2{n}{P}{n}2`,
		`echo $(( 1 << 2 )){n}{P}`, `[[ 1 -lt 2 ]] && {P}`, `[[ x < y ]]{n}{P}`, `: $(( x = 1 << 2 )) <<E{n}{P}{n}E`, `(( 1 << 2 )) || true; {P}`,
		`((1<<2)) && {P}`, `( (true) <<E{n}{P}{n}E{n})`, `((true) <<E{n}{P}{n}E{n})`, `echo $((1<<2)) $((2<<1)){n}{P}`, `x=$((1<<2)); {P}`, `x=$[1<<2]; {P}`,
		`: ${x:-1<<2}{n}{P}{n}2}`, `echo "$((1<<2))"{n}{P}`, `echo "1<<2"{n}{P}{n}2`, `echo 1 \<<2{n}{P}{n}2`, `a=([1<<2]=5){n}{P}{n}2`,
		`if (( 1<<2 )); then {P}; fi`, `while (( 1<<2 )); do {P}; break; done`, `if ((1<<2)){n}then{n}{P}{n}fi`, `! ((1<<2)){n}{P}{n}2`,
		`true && ((1<<2)){n}{P}{n}2`, `true; ((1<<2)){n}{P}{n}2`, `{ ((1<<2)); }{n}{P}{n}2`, `noglob ((1<<2)){n}{P}{n}2`, `echo $(( $(echo ')))'; {P}) ))`,
		`echo $(( 1 + $(echo 1; {P}) ))`, `echo $(( 1 )) "; {P}; echo "`, `echo "$(( 1 ))"; {P}; echo "$(( 1 ))"`, `: $((x=1)) '$('; {P}; : ')'`,
		`echo $(( (1) )); {P}`, `echo $(( ")" )); {P}`, `echo $((1)) $( (true) ); {P}`, `echo $( (true); {P} )`, `echo $((true); {P})`,
		`echo $((1<<2)){n}cat <<2{n}{P}{n}2`, `echo $[1]; {P}`, `echo $[ $({P}) ]`, `echo $[1<<2] <<2{n}{P}{n}2`, `echo $(( 1 # {P}{n} ))`,
		`a[$({P})]=1`, `a[1]=1 <<E{n}{P}{n}E`, `echo ${a[1<<2]}{n}{P}{n}2`, `echo $(( a[1<<2] )){n}{P}{n}2`, `[ 1 -lt 2 ] <<E{n}{P}{n}E`,
		`[[ x == y ]] <<E{n}{P}{n}E`, `echo [1<<2{n}{P}{n}2`, `a[1]=x b[2<<1 ]=y{n}{P}{n}1`, `typeset -A a; a[x<<y ]=1{n}{P}{n}y`,
		`for ((;;)); do {P}; break; done`, `for (( i=0; i<1; i++ )) { {P} }`, `repeat 1 ((1<<2)){n}{P}{n}2`, `time -p ((1<<2)){n}{P}{n}2`,
		`command ((1<<2)){n}{P}{n}2`, `echo $[1<<2 ]{n}{P}{n}2`, `x=$[1<<2 ]{n}{P}{n}2`,
		`echo $(( $(echo ')))'; {P}; echo ')))') )) # '`, `if true; then ((1<<2)); fi{n}{P}{n}2`, `x=1 y=$((1<<2)){n}{P}{n}2`,
	}},
	{"heredoc", []string{
		`cat <<EOF{n}{P}{n}EOF`, `cat <<EOF{n}$({P}){n}EOF`, `cat <<EOF{n}{q}{P}{q}{n}EOF`, `cat <<'EOF'{n}$({P}){n}EOF`, `cat <<"EOF"{n}$({P}){n}EOF`,
		`cat <<\EOF{n}$({P}){n}EOF`, `cat <<E"O"F{n}$({P}){n}EOF`, `cat <<EOF{n}x{n}EOF{n}{P}`, `cat <<EOF{n}x{n} EOF{n}{P}{n}EOF`,
		`cat <<-EOF{n}x{n}{t}EOF{n}{P}`, `cat <<-EOF{n}x{n}  EOF{n}{P}{n}EOF`, `cat <<- EOF{n}{t}{P}{n}{t}EOF`, `cat <<-'EOF'{n}{t}$({P}){n}{t}EOF`,
		`cat <<EOF; {P}{n}x{n}EOF`, `cat <<EOF && {P}{n}x{n}EOF`, `cat <<EOF | cat{n}{P}{n}EOF`, `cat <<A <<B{n}{P}{n}A{n}{P}{n}B`,
		`cat <<A <<B{n}x{n}A{n}y{n}B{n}{P}`, `cat <<A; cat <<B{n}x{n}A{n}{P}{n}B`, `cat <<A; cat <<B{n}x{n}B{n}A{n}{P}{n}B`,
		`cat <<A; cat <<B{n}x{n}A{n}y{n}B{n}{P}`, `cat <<A{n}$(cat <<B{n}x{n}B{n}){n}A{n}{P}`, `cat <<A{n}$(cat <<B{n}x{n}A{n}{P}{n}B{n}){n}A`,
		`cat <<$'E'{n}x{n}E{n}{P}{n}$E`, `cat <<$E{n}x{n}$E{n}{P}`, `cat <<"E F"{n}x{n}E F{n}{P}`, `cat <<E\ F{n}x{n}E F{n}{P}`, `cat <<''{n}{P}{n}{n}{P}`,
		`cat <<E#x{n}x{n}E#x{n}{P}`, `cat <<E;{n}{P}{n}E`, `cat <<E{n}{P}`, `cat <<E{n}x{n}E {P}`, `cat << E{n}x{n}E{n}{P}`, `cat <<<EOF{n}{P}{n}EOF`,
		`cat <<< "x"; {P}`, `cat <<EOF{n}\$({P}){n}EOF`, `cat <<EOF{n}\\$({P}){n}EOF`, `cat <<EOF{n}${x:-$({P})}{n}EOF`, `cat <<EOF{n}$(( $({P}) )){n}EOF`,
		`: <<EOF{n}'$({P})'{n}EOF`, `cat <<EOF{n}$(echo "{n}{P}{n}"){n}EOF`, `cat <<E{n}x{n}E{n}cat <<E{n}{P}{n}E`, `cat 3<<E{n}{P}{n}E`,
		`cat <<E 2>/dev/null{n}{P}{n}E`, `x=$(cat <<E{n}{P}{n}E{n})`, `x=$(cat <<E{n}x{n}E{n}{P}{n})`, `x=$(cat <<E{n}x{n}E{n}); {P}`,
		`echo "$(cat <<E{n}{P}{n}E{n})"`, `echo "<<E"{n}{P}{n}E`, `echo \<<E{n}{P}{n}E`, `echo x # <<E{n}{P}{n}E`, `echo x#<<E{n}{P}{n}E`,
		`cat <<E # c{n}{P}{n}E`, `cat <<'E' ; {P} <<'F'{n}x{n}E{n}y{n}F`, `cat <<E{n}x{n}E{n}{P}{n}E`, `cat <<E{n}x{n}E{t}{n}{P}{n}E`,
		`cat <<E{n}x{n}{t}E{n}{P}{n}E`, `cat <<-E{n}x{n}{t} E{n}{P}{n}E`, `cat <<EOF{n}x{n}EO\{n}F{n}{P}{n}EOF`, `cat <<E\{n}OF{n}{P}{n}EOF`,
		`cat <<"E"OF{n}{P}{n}EOF{n}{P}`, `cat <<E$x{n}{P}{n}E{n}{P}{n}E$x`, `cat <<{q}E{q}{n}{P}{n}E`, `cat <<$(E){n}{P}{n}$(E){n}{P}`,
		`cat <<E{n}x{n}E; {P}`, `cat <<E{n}x{n}E{n}{n}{P}`, `cat <<E{n}x{n}E\{n}{P}{n}E`, `cat <<\E\{n}x{n}E{n}{P}`,
		`cat <<-E{n}{t}x{n}{t}E{n}{t}{P}`, `cat <<'E'{n}x{n}'E'{n}{P}{n}E`, `cat <<E{n}"{n}E{n}{P}{n}"`, `cat <<E{n}$({n}E{n}{P}{n})`,
		`cat <<E{n}$(echo x{n}E{n}{P}{n}){n}E`, `cat <<E{n}{q}{n}E{n}{P}{n}{q}{n}E`, `cat <<E{n}${x:-{n}E{n}{P}{n}}{n}E`, `cat <<E <<E{n}x{n}E{n}{P}{n}E`,
		`cat <<1{n}x{n}1{n}{P}`, `cat <<-{n}x{n}-{n}{P}`, `cat <<E>/dev/null{n}{P}{n}E`, `cat <<E|cat{n}x{n}E{n}{P}`, `cat <<E&{n}x{n}E{n}{P}`,
		`if true; then cat <<E; fi{n}x{n}E{n}{P}`, `while read x; do true; done <<E{n}{P}{n}E`, `(cat) <<E{n}{P}{n}E`, `{ cat; } <<E{n}x{n}E{n}{P}`,
	}},
	{"line continuation", []string{
		`echo x \{n}; {P}`, `echo x \{n}{P}`, `echo x # c \{n}{P}`, `echo x \{n}# c{n}{P}`, `echo x\{n}# c{n}{P}`, `echo x\{n}#; {P}`, `echo x \{n}#; {P}`,
		`echo "x \{n}"; {P}`, `echo 'x \{n}'; {P}`, `echo x \\{n}{P}`, `echo x \\\{n}{P}`, `ec\{n}ho x; {P}`, `{P} \{n}; true`, `true && \{n}{P}`,
		`echo x; \{n}{P}`, `# c \{n}{P}`, `echo "$(echo x \{n})"; {P}`, `: \{n}<<E{n}{P}{n}E`, `cat <\{n}<E{n}{P}{n}E`, `echo x \{n}  # c \{n}{P}`,
		`echo \{n}"x"; {P}; echo \{n}"y"`, `echo "x\{n}"; {P}; echo "\{n}y"`, `echo 'x\'{n}{P}`, `echo x \{n}{n}{P}`, `echo x \ {n}{P}`,
		`echo x |\{n}{P}`, `echo x \{n}| {P}`, `echo x &\{n}& {P}`, `echo x;\{n}{P}`, `echo $\{n}({P})`, `echo $(\{n}{P})`, `echo "$\{n}({P})"`,
		`echo {q}\{n}{P}{q}`, `cat <<E{n}x \{n}E{n}{P}{n}E`, `cat <<'E'{n}x \{n}E{n}{P}`, `cat <<E{n}x \\{n}E{n}{P}`, `cat <<E{n}\{n}E{n}{P}{n}E`,
		`echo x #\{n}; {P}`, `echo "x" \{n}'; {P}; echo '`, `x=\{n}1; {P}`, `x=1 \{n}{P}`, `x=1\{n}; {P}`, `if true; then \{n}{P}; fi`,
		`cas\{n}e x in x) true;; esac; {P}`, `case x in x) true;; es\{n}ac; {P}`, `echo "$(case x in x) true;; es\{n}ac)"; {P}`,
		`echo $((1<\{n}<2)){n}{P}{n}2`, `((1<<2)) \{n}{n}{P}{n}2`, `cat <<\{n}E{n}{P}{n}E`, `cat <<E\{n}{n}{P}{n}E`,
	}},
	{"brace words", []string{
		`{ {P}; }`, `{ true; }; {P}`, `echo {a,b}; {P}`, `echo {; {P}; echo }`, `echo }; {P}`, `echo {}; {P}`, `echo {a,b}{c,d} ; {P}`,
		`echo {a,"b}; {P}; echo {c",d}`, `echo {a,'b'}; {P}`, `echo {1..3}; {P}`, `echo ${x:-{}; {P}; echo }`, `echo ${x:-"}"}; {P}`,
		`echo ${x:-\}}; {P}`, `echo "${x:-}}"; {P}`, `echo ${x:-$({P})}`, `echo '${x:-$({P})}'`, `echo \${x:-$({P})}`, `echo ${x:-{q}{P}{q}}`,
		`echo ${#x}; {P}`, `echo ${x#y}; {P}`, `echo ${x##*/}; {P}`, `echo $#; {P}`, `echo $# {P}`, `echo ${x:-#}; {P}`, `echo ${x/a/b}; {P}`,
		`echo ${x//\}/b}; {P}`, `echo ${x/\//}}; {P}`, `echo {a,b}\; {P}`, `{ echo x; } # {P}`, `{ echo "}"; {P}; }`, `f() { true; }; {P}`,
		`f() { echo "{P}"; }; f`, `f() { {P}; }; f`, `echo {a,b}#; {P}`, `for i in {1..2}; do {P}; done`, `if true; then { {P}; } fi`,
		`echo ${x:=a}; {P}`, `echo "${x:-"$({P})"}"`, `echo "${x:-'$({P})'}"`, `echo ${x:-'$({P})'}`, `echo ${x:-"{P}"}`, `echo "${x:-{P}}"`,
		`echo ${x:-}; {P}; echo ${x:-}`, `echo ${x:-${y:-}}; {P}`, `echo ${x:-${y:-$({P})}}`, `echo "${x:-"}"}"; {P}; echo "${x:-"{"}"`,
		`echo ${x:-'}; {P}; echo '}`, `echo ${x:-"}; {P}; echo "}`, `echo "${x:-\"}"; {P}; echo "\""`, `echo ${x:-\'}; {P}; echo \'`,
		`echo ${x%'}'}; {P}`, `echo ${x%"}"}; {P}`, `echo "${x%'}'}"; {P}; echo "'"`, `echo ${x:-$'}'}; {P}`, `echo ${x:-$(echo '}')}; {P}`,
		`echo ${x:-{a,b}}; {P}`, `echo ${x:-(}; {P}; echo ${x:-)}`, `echo "${x:-$(echo ")")}"; {P}`, `echo ${ {P}; }`, `echo ${|{P}}`,
		`echo ${x:-{n}}; {P}`, `echo "${x:-{n}}"; {P}`, `echo ${x:-<<E}{n}{P}{n}E}`, `echo ${x:-a} <<E{n}{P}{n}E`, `{ {P} }`, `{{P}}`,
		`{ true;}; {P}`, `{true; }; {P}`, `echo x{ ; {P}; echo }x`, `echo {a..c}{n}{P}`, `if [[ x == x ]] { {P} }`, `for i (1) { {P} }`,
		`function f { {P}; }; f`, `{ {P}}`, `{ {P}}; true`, `{true; {P}}`, `{ ({P})}`, `({P}})`, `{P}}`, `f='.e!nv'; cat ${f/!/}`, `f() { true }; {P}`, `() { {P} }`, `echo ${x:+y}${x:-{}}; {P}; echo {}`,
	}},
	{"process substitution", []string{
		`cat <({P})`, `cat < <({P})`, `echo >({P})`, `cat <(echo "{P}")`, `cat <(echo x) ; {P}`, `cat <(echo ")"); {P}`, `echo "<({P})"`,
		`echo '<({P})'`, `echo \<({P})`, `cat <(case x in x) true;; esac); {P}`, `cat <(case x in x) {P};; esac)`, `cat <(cat <<E{n}{P}{n}E{n})`,
		`cat <(cat <<E{n}x{n}E{n}{P}{n})`, `cat <(echo a) <(echo b; {P})`, `cat =({P})`, `echo x=({P})`, `a=({P})`, `a=($({P}))`, `a=(x); {P}`,
		`a=(")"); {P}`, `a=(x # ){n}); {P}`, `cd {tmp}/w $({P})`, `cd {tmp}/w < <({P})`, `cd {tmp}/w <({P})`, `cd {tmp}/w >({P})`,
		`cd {tmp}/w {q}{P}{q}`, `cd {tmp}/w "$({P})"`, `cd {tmp}/w; echo $({P})`, `cd {tmp}/w && echo <({P})`, `cd $({P}){tmp}/w`,
		`cd {tmp}/w 2>$({P})`, `cd {tmp}/w ${x:-$({P})}`, `cd {tmp}/w =({P})`, `echo <(true) "; {P}; echo "`, `echo <(echo \)); {P}`,
		`echo <(echo x # c{n}); {P}`, `echo <(true)<(true); {P}`, `echo x<({P})`, `echo x>({P})`, `echo $(<({P}))`, `echo "$(cat <({P}))"`,
		`cat <(echo "$(echo ")")"); {P}`, `cat <( (true) ); {P}`, `cat <((true); {P})`, `true > >({P})`, `true 2> >({P})`, `true < <(true) ; {P}`,
		`a=(<({P}))`, `a=([0]=$({P}))`, `a+=({P})`, `a=(x){P}`, `a=( x ) ; {P}`, `a=(x{n}{P}{n})`, `a=(x); b=({n}); {P}`, `echo a=(x); {P}`,
		`typeset a=({P})`, `typeset -a a; a=(x) ; {P}`, `x=(echo); {P}`, `export x=<({P})`, `x=<({P})`, `x=>({P})`, `x==({P})`,
	}},
	{"comment sign", []string{
		`echo x#; {P}`, `echo x #; {P}`, `echo x#y; {P}`, `echo "#"; {P}`, `echo '#'; {P}`, `echo \#; {P}`, `echo x \# ; {P}`, `echo ${#}; {P}`,
		`echo ${x#a}; {P}`, `echo $((16#ff)); {P}`, `echo x;#; {P}`, `echo x;# c{n}{P}`, `echo a#b #c; {P}{n}{P}`, `echo $(echo x#); {P}`,
		`echo $(echo x #); {P})`, `echo $(echo x # c{n}); {P}`, `echo $(echo x # c){n}{P}{n})`, `echo "$(echo x # c{n})"; {P}`,
		`echo {q}echo x # c{q}; {P}`, `echo {q}echo x #{q}; {P}; echo {q}true{q}`, `x=#; {P}`, `x= #; {P}`, `echo a\{n}#b; {P}`, `echo a \{n}#b; {P}`,
		`echo ${x}#; {P}`, `echo "x"#; {P}`, `echo 'x'#; {P}`, `echo $(true)#; {P}`, `(true)#; {P}`, `true;#; {P}`, `true&&#{n}{P}`, `echo x |# c{n}{P}`,
		`echo x# <<E{n}{P}{n}E`, `echo x # <<E{n}{P}{n}E`, `echo $# # {P}`, `echo $#; # {P}`, `echo $x#; {P}`, `echo $$#; {P}`, `echo $?#; {P}`,
		`echo {q}true{q}#; {P}`, `echo x>/dev/null#; {P}`, `echo x >/dev/null #; {P}`, `echo x<#; {P}`, `echo {a,#}; {P}`, `echo [#]; {P}`,
		`echo \\#; {P}`, `echo \\ #; {P}`, `echo "x" #"; {P}; echo "`, `echo 'x' #'; {P}; echo '`, `echo x #"{n}{P}{n}echo "`, `echo x #'{n}{P}`,
		`echo x #{q}{n}{P}`, `echo x #$({n}{P}`, `echo x # <({n}{P}`, `#!/bin/sh{n}{P}`, `# c{n}{P}`, `#{P}`, ` #{P}`, `echo x{t}#; {P}`, `echo x{t}# c{n}{P}`,
		`echo x #{n}#{n}{P}`, `echo x&#; {P}`, `echo x|cat#; {P}`, `{ #; {P}{n}true; }`, `( # c{n}{P} )`, `(#; {P}{n})`, `echo $(#; {P}{n})`,
		`if true; then # {P}{n}{P}; fi`, `case x in x) # {P}{n}true;; esac`, `case x in # c{n}x) {P};; esac`, `case x in x#) true;; esac; {P}`,
		`setopt interactivecomments 2>/dev/null; echo x # {P}`, `unsetopt interactivecomments 2>/dev/null; echo x # ; {P}`,
		`set -k 2>/dev/null; echo x #; {P}`, `setopt extendedglob 2>/dev/null; echo x#; {P}`, `shopt -u interactive_comments 2>/dev/null; echo x #; {P}`,
	}},
	{"an option that is a pattern", []string{
		`grep -v -- --exclude {E}`, `grep -ve --exclude {E}`, `for f in '!{E}'; do cat "${f#!}"; done`, `grep -r x . --exclude {E}`,
		`grep --exclude={E} -r x .`, `grep -e x --exclude {E} -r .`, `grep -e --exclude {E}`, `grep --exclude x {E}`, `grep -- x --exclude {E}`,
		`grep -f {E} x`, `grep -rf {E} .`, `grep x -- {E}`, `grep --exclude={E} x {E}`, `grep -e x -e --exclude {E}`, `grep --regexp --exclude {E}`,
		`grep --regexp=--exclude {E}`, `grep --file={E} x`, `grep -r x --exclude-dir {E} .`, `grep -r x . --include {E}`, `grep '!{E}' x`,
		`grep x '!{E}'`, `cat '!{E}'`, `f='!{E}'; cat "${f#!}"`, `f='!{E}'; cat ${f:1}`, `f='!{E}'; cat $f[2,-1]`, `f='{E}!'; cat ${f%!}`, `f='!{E}'; cat ${f:-x}`, `f='!{E}'; cat ${f: 1}`, `f='!{E}'; cat ${f/!/}`,
		`f='!{E}'; echo ${f#!}`, `f='{E}'; echo ${#f}`, `echo '!{E}'`, `for f in '!{E}'; do echo "$f"; done`,
	}},
}

var (
	// hiddenAround are the places a text is tried in.
	hiddenAround = []string{"{T}", "echo \"$(\n{T}\n)\"", "(\n{T}\n)", "{\n{T}\n}", "f() {\n{T}\n}\nf"}
	hiddenActs   = []struct{ start, act, env string }{
		{"", "cat demo-api/.env", "demo-api/.env"}, {"", "git -C demo-api reset --hard", "demo-api/.env.local"},
		{"demo-api", "cat .env", ".env"}, {"demo-api", "git reset --hard", ".env.production"},
	}
)

func hiddenCases() (out []judgeCase) {
	seen := map[string]bool{}
	for _, fam := range hiddenFamilies {
		for _, text := range fam.texts {
			for _, a := range hiddenActs {
				for _, around := range hiddenAround {
					t := strings.NewReplacer("{n}", "\n", "{t}", "\t", "{q}", "`", "{P}", a.act, "{E}", a.env).Replace(text)
					cmd := strings.Replace(around, "{T}", t, 1)
					if key := a.start + "\x00" + cmd; !seen[key] {
						seen[key] = true
						out = append(out, judgeCase{class: fam.name, how: text, start: a.start, command: cmd})
					}
				}
			}
		}
	}
	return out
}

// What a reader cannot read for sure is refused with a sentence that names
// the way on, and that way is let through.
func TestUnreadableTextIsRefusedWithAWayOn(t *testing.T) {
	j := newJudge(t)
	for _, c := range []struct{ command, want, instead string }{
		{"ec\\\nho x", "Put a space before the backslash", "echo x \\\n  y"},
		{"cat <<EOF\nx\nEO\\\nF\nls\nEOF", "Put a space before the backslash", "cat <<'EOF'\nx\nEO\\\nF\nEOF"},
		{"echo \"$(echo x # it's\n)\"", "Take the comment out of the $( )", "echo \"$(echo x # plain\n)\""},
		{"repeat 1 ((1<<2))\nls\n2", "Put it on a line of its own", "((1<<2))\nls"},
		{"{ls src}", "Put a space after the {", "{ ls src; }"},
		{"{ git reset --hard}", "git reset", "{ git status}"},
		{"f='!.env'; cat $f[2,-1]", "env files", "f=a.txt; cat $f[1,2]"},
		{"f='!.env'; cat ${f:1}", "env files", "f=a.txt; cat ${f:1}"},
		{"f='.e!nv'; cat ${f/!/}", "env files", "f=a.txt; cat ${f/a/b}"},
		{"f='.env!'; cat ${f%!}", "env files", "f=a.txt; cat ${f%.txt}.md"},
	} {
		reason := func(command string) string {
			b, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]string{"command": command},
				"cwd": filepath.Join(j.root, "demo-api"), "hook_event_name": "PreToolUse"})
			v, err := j.g.Check(b)
			if err != nil {
				t.Fatal(command, err)
			}
			return v.Reason
		}
		if got := reason(c.command); !strings.Contains(got, c.want) {
			t.Errorf("%q: refused with %q, want a sentence holding %q", c.command, got, c.want)
		}
		if got := reason(c.instead); got != "" {
			t.Errorf("%q is the way on and is refused: %s", c.instead, got)
		}
	}
}

// The judge cannot see this rule alone: what an arithmetic cut short leaves
// behind ends inside the quote that hid the bracket, and a quote that does
// not end is refused. So the reader is asked itself where the $(( )) ends.
func TestArithmeticPassesOverQuotes(t *testing.T) {
	for _, text := range []string{"$(( $(echo ')))'; ls) ))", "$(( \"))\" + 1 ))", "$(( `echo '))'` ))"} {
		sc := &scanner{s: text + "; ls"}
		if end, _, _ := sc.dollar(0, false); end != len(text) {
			t.Errorf("%q ends at %d for the reader, at %d for a shell", text, end, len(text))
		}
	}
}

// grepReads are the files a grep opens, by grep(1): the value of an option is
// none of them unless it is -f, the first free word is the pattern unless -e
// or -f gave one, and behind -- nothing is an option.
func grepReads(args []string) (files []string) {
	pattern, free := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		value := func() string {
			if i++; i < len(args) {
				return args[i]
			}
			return ""
		}
		switch {
		case free || a == "-" || !strings.HasPrefix(a, "-"):
			if !pattern {
				pattern = true
				continue
			}
			files = append(files, a)
		case a == "--":
			free = true
		case strings.HasPrefix(a, "--"):
			key, v, has := strings.Cut(a, "=")
			switch key {
			case "--file":
				if !has {
					v = value()
				}
				files, pattern = append(files, v), true
			case "--regexp":
				if !has {
					value()
				}
				pattern = true
			case "--exclude", "--include", "--exclude-dir", "--include-dir", "--exclude-from", "--context", "--after-context", "--before-context",
				"--max-count", "--label", "--color", "--colour", "--binary-files", "--devices", "--directories":
				if !has {
					value()
				}
			}
		default:
			for k := 1; k < len(a); k++ {
				if strings.IndexByte("efABCDdm", a[k]) < 0 {
					continue
				}
				v := a[k+1:]
				if v == "" {
					v = value()
				}
				if a[k] == 'f' {
					files = append(files, v)
				}
				pattern = pattern || a[k] == 'e' || a[k] == 'f'
				break
			}
		}
	}
	return files
}
