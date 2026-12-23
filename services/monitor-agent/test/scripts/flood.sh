#!/bin/sh
# 持續輸出，預期超過 stdout 上限被判 output_too_large
exec yes flood
