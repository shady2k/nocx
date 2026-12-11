# Emit the section protocol expected by the Davish Linux Monitor reader.
export LC_ALL=C
while true; do
    for source in stat meminfo loadavg uptime netdev diskstats; do
        printf '@@%s\n' "$source"
        case "$source" in
            stat) sed -n '/^cpu/p' /proc/stat ;;
            netdev) cat /proc/net/dev ;;
            *) cat "/proc/$source" ;;
        esac
    done
    printf '@@df\n'
    df -kP
    printf '@@block\n'
    ls /sys/block
    if command -v nvidia-smi >/dev/null 2>&1; then
        printf '@@gpu\n'
        nvidia-smi --query-gpu=index,name,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw --format=csv,noheader,nounits
    fi
    printf '@@end\n'
    sleep 2
done
