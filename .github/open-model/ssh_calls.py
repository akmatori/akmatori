"""All SSH commands that reached the gateway tool, with verdict and place of 'servers'. usage: ssh_calls.py <transcript>"""
import re, sys
text = open(sys.argv[1], errors="replace").read()
calls=[]; total=blocked=outside=0
for b in re.split(r"(?m)^(?=\[\d{4}-\d\d-\d\dT[\d:.]+Z\] )", text):
    m = re.match(r"\[\d{4}-\d\d-\d\dT([\d:]+)\.\d+Z\] (\S+)", b)
    if not m: continue
    if m[2]=="ASSISTANT": calls=re.findall(r"(?ms)^  \(call\) (.*?)(?=^  \(call\) |\Z)", b)
    elif m[2]=="TOOLRESULT":
        c=calls.pop(0) if calls else ""
        n=len(re.findall(r'"?success"?: ?(?:true|false)', b)) if ("ssh." in c and c.startswith(("gateway_call","execute_script"))) else 0
        total+=n; blocked+=b.count("command blocked")
        if c.startswith("gateway_call") and re.search(r'\}, "servers": ', c): outside+=1
print(f"commands answered by the SSH tool: {total}, of these refused: {blocked}; calls with 'servers' outside args: {outside}")
