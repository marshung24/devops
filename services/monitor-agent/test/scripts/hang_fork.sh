#!/bin/sh
# 衍生參數帶 MA-TAG 的長睡子程序後自身等待；用於逾時時連同子程序終止（以 MA-TAG 計數殘留）
sh -c 'sleep 3600; true' MA-TAG &
wait
